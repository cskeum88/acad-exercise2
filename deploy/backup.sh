#!/usr/bin/env bash
# 백업과 운영 서버 표시 (9-3단계). install.sh 가 /usr/local/sbin/campusmobility-backup 으로 둔다.
#
# 백업은 WAL-G 가 한다: 하루 한 번 DB 전체(기본 백업)를 올리고, 그 사이에는 바뀐 기록(WAL)을
# 50초 안에 올린다. 모두 서버 밖 저장소(운영은 AWS S3 서울)에 암호화해 둔다. 서버의 키로는 지울 수 없다.
#
# 운영 서버 표시: 저장소의 active-server 에 지금 일할 서버의 이름을 적는다. 다른 서버의 이름이 적히면
# 이 서버는 1분 안에 앱을 끄고, 마지막 기록을 올린 뒤 쉰다(standby). 쉬는 서버는 앱을 켜지 않고
# 백업도 올리지 않는다. 다시 일하게 하려면 그 서버에 백업을 풀어야 한다(restore): 쉬는 동안 다른
# 서버가 받은 기록이 없기 때문이다.
#
#   sudo campusmobility-backup status        지금 상태 (운영 서버 표시, 마지막으로 올린 기록, 백업 목록)
#   sudo campusmobility-backup base-backup   지금 DB 전체를 올린다 (하루 한 번은 저절로)
#   sudo campusmobility-backup restore [--old-server-dead]
#                                            이 서버를 일하는 서버로 표시하고 최신 백업을 푼다 (install.sh --restore 가 부른다)
#
# 그 밖의 명령은 PostgreSQL 과 systemd 가 부른다: wal-push, wal-fetch, guard.

set -Eeuo pipefail

CONF=/etc/campusmobility/backup.conf
SECRETS=/etc/campusmobility/backup.env
WALG=/usr/local/lib/campusmobility/wal-g
STANDBY=/var/lib/campusmobility/standby
PG_VERSION=18
PGDATA=/var/lib/postgresql/$PG_VERSION/main
MARKER='active-server'
KEY_ID=backup-key-id
HANDOVER_WAIT=150 # 옛 서버의 타이머(1분) + 마지막 기록 올리기(최대 60초) + 여유

die() { printf '%s\n' "$*" >&2; exit 1; }
log() { printf '%s\n' "$*"; }

[ -r "$CONF" ] || die "백업 설정이 없습니다 ($CONF). 서버 설정에 BACKUP_S3_PREFIX 를 적고 install.sh 를 실행하세요"
[ -r "$SECRETS" ] || die "백업 키 파일을 읽을 수 없습니다 ($SECRETS)"
# 설정 파일은 실행하지 않고 이름=값 줄만 읽는다
read_env() {
	local line
	while IFS= read -r line || [ -n "$line" ]; do
		[[ "$line" =~ ^[[:space:]]*(#|$) ]] && continue
		[[ "$line" =~ ^(SERVER_NAME|BACKUP_[A-Z0-9_]+)=(.*)$ ]] || die "$1: 읽을 수 없는 줄 (SERVER_NAME, BACKUP_ 로 시작하는 이름만)"
		printf -v "${BASH_REMATCH[1]}" '%s' "${BASH_REMATCH[2]}"
	done <"$1"
}
read_env "$CONF"
read_env "$SECRETS"
: "${SERVER_NAME:?}" "${BACKUP_S3_PREFIX:?}" "${BACKUP_ACCESS_KEY_ID:?}" "${BACKUP_SECRET_ACCESS_KEY:?}"

walg() {
	env -i PATH=/usr/bin:/bin HOME=/var/lib/postgresql \
		WALG_S3_PREFIX="$BACKUP_S3_PREFIX" \
		AWS_REGION="${BACKUP_S3_REGION:-ap-northeast-2}" \
		${BACKUP_S3_ENDPOINT:+AWS_ENDPOINT="$BACKUP_S3_ENDPOINT" AWS_S3_FORCE_PATH_STYLE=true} \
		AWS_ACCESS_KEY_ID="$BACKUP_ACCESS_KEY_ID" AWS_SECRET_ACCESS_KEY="$BACKUP_SECRET_ACCESS_KEY" \
		${BACKUP_SECRET_KEY:+WALG_LIBSODIUM_KEY="$BACKUP_SECRET_KEY" WALG_LIBSODIUM_KEY_TRANSFORM=base64} \
		WALG_PREVENT_WAL_OVERWRITE=true \
		PGHOST=/var/run/postgresql PGUSER=postgres PGDATABASE=postgres \
		"$WALG" "$@"
}
SELF=$(readlink -f "$0")
as_postgres() { if [ "$(id -un)" = postgres ]; then "$@"; else runuser -u postgres -- "$@"; fi; }
psql_pg() { as_postgres psql -X -q -At -v ON_ERROR_STOP=1 "$@"; }

# 저장소의 작은 글(운영 서버 표시, 키 표시)은 압축·암호화하지 않고 둔다: 저장소 화면에서 바로 읽게
read_note() { # 없으면 빈 값. 저장소에 닿지 않으면 실패
	local out err rc=0
	err=$(mktemp)
	out=$(timeout 20 "$SELF" _walg st cat "$1" 2>"$err") || rc=$?
	if [ "$rc" = 0 ]; then
		printf '%s' "$out" | tr -d '[:space:]'
	elif grep -qiE 'not ?found|NoSuchKey|does not exist|no such' "$err"; then
		rc=0
	else
		cat "$err" >&2
	fi
	rm -f "$err"
	return "$rc"
}
write_note() { # write_note 이름 값
	local f rc=0
	f=$(mktemp)
	printf '%s\n' "$2" >"$f"
	timeout 30 "$SELF" _walg st put --no-compress --no-encrypt "$f" "$1" >/dev/null || rc=$?
	rm -f "$f"
	return "$rc"
}
key_id() { printf '%s' "$BACKUP_SECRET_KEY" | base64 -d | sha256sum | cut -c1-16; }

# 보낼 준비가 된 기록이 모두 올라갈 때까지 기다린다 (최대 초)
wait_archived() {
	for _ in $(seq 1 "$1"); do
		[ "$(psql_pg -c "SELECT count(*) FROM pg_ls_archive_statusdir() WHERE name LIKE '%.ready'")" = 0 ] && return 0
		sleep 1
	done
	return 1
}

cmd=${1:-}
shift || true
case "$cmd" in
_walg) # 안에서 쓰는 명령: 설정을 읽은 WAL-G
	walg "$@"
	;;
wal-push) # PostgreSQL 의 archive_command
	[ ! -e "$STANDBY" ] || die "쉬는 서버(운영 서버 표시가 다른 서버)라 기록을 올리지 않습니다"
	walg wal-push "$1"
	;;
wal-fetch) # PostgreSQL 의 restore_command
	walg wal-fetch "$1" "$2"
	;;
guard) # 부팅할 때와 1분마다 (campusmobility-guard.timer)
	if ! active=$(read_note "$MARKER"); then
		log "저장소에 닿지 않아 운영 서버 표시를 확인하지 못했습니다. 그대로 둡니다"
		exit 0
	fi
	[ -n "$active" ] && [ "$active" != "$SERVER_NAME" ] || exit 0
	[ ! -e "$STANDBY" ] || exit 0
	log "운영 서버 표시가 $active 입니다. 이 서버($SERVER_NAME)의 앱을 끄고 마지막 기록을 올린 뒤 쉽니다"
	systemctl stop campusmobility.service 2>/dev/null || true
	result=pg-down
	if systemctl is-active --quiet "postgresql@$PG_VERSION-main"; then
		psql_pg -c "SELECT pg_switch_wal()" >/dev/null || true
		if wait_archived 60; then
			result=ok
			log "마지막 기록을 올렸습니다"
		else
			result=archive-timeout
			log "마지막 기록을 60초 안에 올리지 못했습니다"
		fi
	fi
	install -d -m 0755 "$(dirname "$STANDBY")"
	printf '%s\n' "운영 서버 표시: $active ($(date -Is))" >"$STANDBY"
	# 넘겨받는 서버가 기다리는 답: 누구에게 넘겼는지|언제|마지막 기록을 올렸는지
	write_note "standby-$SERVER_NAME" "$active|$(date +%s)|$result" || log "넘겨준다는 답을 저장소에 적지 못했습니다"
	log "쉬는 서버가 되었습니다. 다시 일하게 하려면 백업을 풀어야 합니다: sudo ./install.sh --restore"
	;;
base-backup)
	[ ! -e "$STANDBY" ] || die "쉬는 서버라 백업하지 않습니다"
	as_postgres "$SELF" _walg backup-push "$PGDATA"
	;;
has-backups) # 저장소에 기본 백업이나 기록이 하나라도 있으면 0, 없으면 1, 저장소에 닿지 않으면 2
	out=$(timeout 30 "$SELF" _walg st ls 2>/dev/null) || { echo "저장소에 닿지 않습니다" >&2; exit 2; }
	printf '%s\n' "$out" | grep -qE 'basebackups_005|wal_005'
	;;
has-base-backup) # 기본 백업이 하나라도 있으면 0
	timeout 30 "$SELF" _walg backup-list 2>/dev/null | grep -q 'base_'
	;;
key-check) # 이 서버의 암호화 키가 저장소의 백업과 같은 키인지 본다. 처음이면 키 표시를 남긴다
	[ -n "${BACKUP_SECRET_KEY:-}" ] || die "BACKUP_SECRET_KEY 가 없습니다"
	have=$(read_note "$KEY_ID") || die "저장소에 닿지 않습니다"
	mine=$(key_id)
	if [ -z "$have" ]; then
		write_note "$KEY_ID" "$mine"
	elif [ "$have" != "$mine" ]; then
		die "이 서버의 백업 암호화 키($mine)가 저장소의 백업을 만든 키($have)와 다릅니다. 처음 서버의 backup.env 사본을 두세요"
	fi
	;;
active) # 운영 서버 표시를 보인다
	read_note "$MARKER"
	echo
	;;
claim-if-free) # 운영 서버 표시가 비어 있으면 이 서버를 적는다. 다른 서버가 적혀 있거나 이 서버가 쉬는 중이면 3
	active=$(read_note "$MARKER") || die "저장소에 닿지 않습니다"
	[ ! -e "$STANDBY" ] || exit 3
	if [ -z "$active" ]; then
		write_note "$MARKER" "$SERVER_NAME"
		log "운영 서버 표시: $SERVER_NAME (처음)"
	elif [ "$active" != "$SERVER_NAME" ]; then
		exit 3
	fi
	;;
restore)
	dead=false
	[ "${1:-}" = --old-server-dead ] && dead=true
	active=$(read_note "$MARKER") || die "저장소에 닿지 않습니다"
	if [ "$active" = "$SERVER_NAME" ] && [ ! -e "$STANDBY" ]; then
		die "이 서버($SERVER_NAME)가 지금 일하는 서버입니다. 백업을 풀면 이 서버의 최신 기록을 덮습니다"
	fi
	"$SELF" has-base-backup || die "저장소에 기본 백업이 없습니다"
	claimed=$(date +%s)
	write_note "$MARKER" "$SERVER_NAME"
	log "운영 서버 표시를 $SERVER_NAME 으로 바꿨습니다 (이전: ${active:-없음})"
	if [ "$dead" = false ] && [ -n "$active" ] && [ "$active" != "$SERVER_NAME" ]; then
		# 옛 서버가 앱을 끄고 마지막 기록을 올렸다는 답을 기다린다. 답이 없으면 풀지 않는다: 옛 서버가 아직
		# 이용자를 받고 있을 수 있다 (두 서버가 함께 받으면 같은 자전거를 두 사람에게 내줄 수 있다)
		log "$active 가 앱을 끄고 마지막 기록을 올리기를 기다립니다 (최대 ${HANDOVER_WAIT}초)"
		answer=
		for _ in $(seq 1 $((HANDOVER_WAIT / 5))); do
			sleep 5
			answer=$(read_note "standby-$active" 2>/dev/null || true)
			IFS='|' read -r to at res <<<"$answer"
			[ "$to" = "$SERVER_NAME" ] && [ "${at:-0}" -ge $((claimed - 5)) ] && break
			answer=
		done
		[ -n "$answer" ] || die "$active 가 ${HANDOVER_WAIT}초 안에 넘겨준다는 답을 하지 않았습니다. $active 를 끈 것을 확인한 뒤 --old-server-dead 를 붙여 다시 실행하세요 (지금은 어느 서버도 이용자를 받지 않을 수 있습니다)"
		if [ "$res" = ok ]; then
			log "$active 가 앱을 끄고 마지막 기록을 올렸습니다 ($((at - claimed))초)"
		else
			log "주의: $active 가 앱은 껐지만 마지막 기록을 올리지 못했습니다 ($res). 마지막 1분 안의 기록이 빠질 수 있습니다. $active 의 DB는 그대로 남아 있습니다"
		fi
	fi
	systemctl stop campusmobility.service 2>/dev/null || true
	systemctl stop "postgresql@$PG_VERSION-main"
	aside=$PGDATA.before-restore-$(date +%Y%m%d-%H%M%S)
	mv "$PGDATA" "$aside"
	install -d -o postgres -g postgres -m 0700 "$PGDATA"
	log "이 서버의 이전 DB는 $aside 에 두었습니다"
	start=$(date +%s)
	as_postgres "$SELF" _walg backup-fetch "$PGDATA" LATEST
	as_postgres touch "$PGDATA/recovery.signal"
	rm -f "$STANDBY"
	systemctl start "postgresql@$PG_VERSION-main"
	for _ in $(seq 1 1800); do
		[ "$(psql_pg -c 'SELECT pg_is_in_recovery()' 2>/dev/null)" = f ] && break
		sleep 1
	done
	[ "$(psql_pg -c 'SELECT pg_is_in_recovery()')" = f ] || die "30분 안에 기록을 다 풀지 못했습니다 (journalctl -u postgresql@$PG_VERSION-main)"
	log "백업을 풀었습니다 ($(($(date +%s) - start))초). 마지막 기록: $(psql_pg -c "SELECT pg_last_xact_replay_timestamp()" 2>/dev/null)"
	"$SELF" base-backup >/dev/null 2>&1 && log "새로 일하는 서버의 기본 백업을 올렸습니다" || log "기본 백업을 올리지 못했습니다. sudo campusmobility-backup base-backup"
	;;
status)
	log "이 서버:          $SERVER_NAME"
	log "운영 서버 표시:   $(read_note "$MARKER" 2>/dev/null || echo '저장소에 닿지 않음')"
	if [ -e "$STANDBY" ]; then log "상태:             쉬는 중 ($(cat "$STANDBY"))"; else log "상태:             일하는 중"; fi
	log "마지막으로 올린 기록: $(psql_pg -c "SELECT coalesce(last_archived_wal, '-') || ' (' || coalesce(round(extract(epoch FROM now() - last_archived_time))::text || '초 전', '-') || ')' FROM pg_stat_archiver")"
	log "올리기 실패:      $(psql_pg -c "SELECT failed_count || '번' || coalesce(' (마지막 ' || last_failed_time::text || ')', '') FROM pg_stat_archiver")"
	log "기본 백업:"
	walg backup-list 2>/dev/null | sed 's/^/  /' || log "  (없거나 저장소에 닿지 않음)"
	;;
archived-age) # 마지막으로 기록을 올린 뒤 지난 초 (확인용)
	psql_pg -c "SELECT coalesce(round(extract(epoch FROM now() - last_archived_time))::int, -1) FROM pg_stat_archiver"
	;;
*)
	sed -n '2,17p' "$SELF" | sed 's/^# \{0,1\}//'
	exit 2
	;;
esac
