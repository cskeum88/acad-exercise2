#!/usr/bin/env bash
# 서버 고장을 가정한 복구 시험 (9-3단계, Phase 1-B 완료 기준 4). 운영자 PC에서 연습 서버에 쓴다.
# 일하는 서버를 일부러 꺼 버리고, 다른 서버에 백업을 풀어 2시간 안에 이용자를 다시 받는지, 잃은 기록이
# 1분 이하인지 잰다. 이용자가 있는 서버에는 쓰지 않는다.
#
#   1. 고장:     deploy/restore-drill.sh crash <A ssh> <A 주소> <B ssh> <B 주소> <B의 server.conf> <묶음.tar.gz>
#                A(일하는 서버)에 시험 관리자와 1초마다 쌓이는 시험 기록을 만들고, A의 전원을 갑자기 끈 뒤
#                B(새 서버)에 install.sh --restore --old-server-dead 로 백업을 푼다
#   2. 옛 서버:  (A의 전원을 다시 켠 뒤) deploy/restore-drill.sh returned <A ssh> <A 주소>
#                A가 스스로 쉬는 서버가 되어 앱을 켜지 않는지 본다
#   3. 넘기기:   deploy/restore-drill.sh handover <지금 서버 ssh> <주소> <넘겨받을 서버 ssh> <주소>
#                둘 다 살아 있을 때 넘기면 잃는 기록이 없는지 본다 (넘겨받을 서버에서 install.sh --restore)
#   4. 치우기:   deploy/restore-drill.sh cleanup <일하는 서버 ssh>
#                시험 관리자를 막고 시험 DB와 이 PC의 사본(DRILL_DIR)을 지운다
#
# DRILL_DIR: 운영자 PC의 폴더(0700). 서버 밖에 두는 비밀값 사본(secrets.env, backup.env)과 시험 관리자의
# 비밀번호를 여기에 둔다. 시험이 끝나면 지운다. SSH_CONFIG 로 ssh 설정 파일을 줄 수 있다.
# STORE_SSH: (연습 저장소만) 저장소 서버의 ssh 이름. 주면 저장소의 파일에 시험 글자가 그대로 보이지 않는지(암호화) 본다.

set -uo pipefail
cmd=${1:-}
shift || true
case "$cmd" in
crash | returned | handover | cleanup) ;;
*)
	sed -n '2,21p' "$0" | sed 's/^# \{0,1\}//'
	exit 2
	;;
esac
D=${DRILL_DIR:?DRILL_DIR 에 운영자 PC의 빈 폴더(0700)를 주세요}
install -d -m 0700 "$D"
SSH=(/usr/bin/ssh -o ConnectTimeout=10)
[ -n "${SSH_CONFIG:-}" ] && SSH+=(-F "$SSH_CONFIG")
SCP=(/usr/bin/scp -q -o ConnectTimeout=10)
[ -n "${SSH_CONFIG:-}" ] && SCP+=(-F "$SSH_CONFIG")
CURL=(curl -s -k -m 10)
ADMIN_PORT=${ADMIN_PORT:-8443}

pass=0
fail=0
ok() { pass=$((pass + 1)); printf '  통과  %s\n' "$*"; }
no() { fail=$((fail + 1)); printf '  실패  %s\n' "$*"; }
expect() { if [ "$2" = "$3" ]; then ok "$1"; else no "$1 (기대 $2, 실제 $3)"; fi; }
step() { printf '\n[%s] %s\n' "$(date +%H:%M:%S)" "$*"; }
done_() {
	printf '\n결과: 통과 %d, 실패 %d\n' "$pass" "$fail"
	[ "$fail" = 0 ]
	exit
}
on() { local h=$1; shift; "${SSH[@]}" "$h" "$@"; }
psql_on() { on "$1" "sudo -u postgres psql -X -At -d ${3:-campus} -c \"$2\""; }
code() { "${CURL[@]}" -o /dev/null -w '%{http_code}' "$@"; }
server_name() { on "$1" "sudo sed -n 's/^SERVER_NAME=//p' /etc/campusmobility/backup.conf"; }
active_of() { on "$1" 'sudo campusmobility-backup active'; }
totp() {
	python3 -I - "$1" <<'PY'
import base64, hashlib, hmac, struct, sys, time
key = base64.b32decode(sys.argv[1] + "=" * (-len(sys.argv[1]) % 8))
h = hmac.new(key, struct.pack(">Q", int(time.time()) // 30), hashlib.sha1).digest()
o = h[-1] & 15
print("%06d" % ((struct.unpack(">I", h[o:o + 4])[0] & 0x7FFFFFFF) % 1000000))
PY
}
json() { python3 -I -c "import json,sys; print(json.load(sys.stdin).get('$1',''))"; }
wait_https() { # wait_https 주소 최대초: 이용자 상태 확인이 200 이 될 때까지. 걸린 초를 찍는다
	local start
	start=$(date +%s)
	while [ $(($(date +%s) - start)) -le "$2" ]; do
		[ "$(code "https://$1/healthz")" = 200 ] && { echo $(($(date +%s) - start)); return 0; }
		sleep 2
	done
	return 1
}
admin_login() { # admin_login 주소: 시험 관리자로 비밀번호 + 인증 앱 로그인. HTTP 코드를 찍는다
	local id pw secret
	id=$(cat "$D/admin-id") pw=$(cat "$D/admin-password") secret=$(cat "$D/admin-totp")
	# 같은 30초 칸의 번호는 한 번만 받으므로 다음 칸을 기다린다
	sleep $((31 - $(date +%s) % 30))
	"${CURL[@]}" -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' \
		-d "{\"adminId\":\"$id\",\"password\":\"$pw\",\"otp\":\"$(totp "$secret")\"}" "https://$1:$ADMIN_PORT/admin/api/v1/login"
}
writer_start() { # writer_start ssh: 1초마다 시험 기록을 남긴다 (DB drill, 표 probe). 앱의 DB(campus)는 건드리지 않는다
	local h=$1
	on "$h" "sudo -u postgres psql -X -q -c 'CREATE DATABASE drill' 2>/dev/null; sudo -u postgres psql -X -q -d drill -c 'SET client_min_messages = warning' -c 'CREATE TABLE IF NOT EXISTS probe (n bigserial PRIMARY KEY, at timestamptz NOT NULL DEFAULT clock_timestamp(), server text NOT NULL, tag text NOT NULL)'" >/dev/null
	printf '%s\n' '#!/bin/bash' 'while :; do' \
		"	psql -X -q -d drill -c \"INSERT INTO probe (server, tag) VALUES ('\$(hostname -s)', '$(cat "$D/tag")')\" || true" \
		'	sleep 1' 'done' | on "$h" 'sudo tee /var/lib/campusmobility/drill-writer.sh >/dev/null'
	on "$h" 'sudo systemctl stop campusmobility-drill-writer 2>/dev/null; sudo systemctl reset-failed campusmobility-drill-writer 2>/dev/null; sudo systemd-run --quiet --unit=campusmobility-drill-writer -p User=postgres /bin/bash /var/lib/campusmobility/drill-writer.sh' >/dev/null
}
writer_stop() { on "$1" 'sudo systemctl stop campusmobility-drill-writer 2>/dev/null; true'; }
probe_last() { psql_on "$1" "SELECT count(*) || ' ' || coalesce(extract(epoch FROM max(at))::bigint::text, '0') FROM probe" drill; }

case "$cmd" in
crash)
	A=${1:?A ssh} A_ADDR=${2:?A 주소} B=${3:?B ssh} B_ADDR=${4:?B 주소} B_CONF=${5:?B 의 server.conf} BUNDLE=${6:?묶음.tar.gz}
	[ -f "$B_CONF" ] && [ -f "$BUNDLE" ] || { echo "B 의 server.conf 와 묶음 파일이 있어야 합니다" >&2; exit 2; }
	step "확인: A 가 일하는 서버이고, B 에 들어갈 수 있음"
	a_name=$(server_name "$A")
	b_name=$(sed -n 's/^SERVER_NAME=//p' "$B_CONF")
	expect "운영 서버 표시가 A($a_name)" "$a_name" "$(active_of "$A")"
	[ -n "$b_name" ] && [ "$b_name" != "$a_name" ] && ok "B 의 서버 이름($b_name)이 A 와 다름" || no "B 의 server.conf 에 다른 SERVER_NAME 이 필요함"
	on "$B" true && ok "B 에 ssh 로 들어감" || no "B 에 들어가지 못함"
	expect "A 가 이용자를 받음" 200 "$(code "https://$A_ADDR/healthz")"
	[ "$fail" = 0 ] || done_

	step "운영자가 서버 밖에 두는 사본: secrets.env, backup.env (이 PC의 $D)"
	on "$A" 'sudo cat /etc/campusmobility/secrets.env' >"$D/secrets.env"
	on "$A" 'sudo cat /etc/campusmobility/backup.env' >"$D/backup.env"
	chmod 0600 "$D"/*.env
	grep -q '^ADMIN_SECRET_KEY=.' "$D/secrets.env" && grep -q '^BACKUP_SECRET_KEY=.' "$D/backup.env" && ok "사본을 받음" || no "사본을 받지 못함"

	step "A 에 시험 관리자(인증 앱 등록까지)와 1초마다 쌓이는 시험 기록을 만듦"
	id=drill$(date +%H%M%S)
	pw=$(openssl rand -base64 18)
	printf '%s\n' "$pw" | on "$A" "sudo campusmobility-admin add $id 복구시험" >/dev/null 2>&1 && ok "시험 관리자 $id" || no "시험 관리자를 만들지 못함"
	setup=$("${CURL[@]}" -H 'Content-Type: application/json' -d "{\"adminId\":\"$id\",\"password\":\"$pw\"}" "https://$A_ADDR:$ADMIN_PORT/admin/api/v1/login")
	secret=$(printf '%s' "$setup" | json secret)
	token=$(printf '%s' "$setup" | json setupToken)
	st=$("${CURL[@]}" -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' \
		-d "{\"setupToken\":\"$token\",\"otp\":\"$(totp "$secret")\"}" "https://$A_ADDR:$ADMIN_PORT/admin/api/v1/login/otp-setup")
	expect "A 에서 인증 앱 등록" 200 "$st"
	printf '%s' "$id" >"$D/admin-id"
	printf '%s' "$pw" >"$D/admin-password"
	printf '%s' "$secret" >"$D/admin-totp"
	printf 'drill-plaintext-%s' "$(openssl rand -hex 6)" >"$D/tag"
	chmod 0600 "$D"/admin-* "$D/tag"
	writer_start "$A"
	# 고장 나는 때를 기록 올리는 주기(50초)와 겹치지 않게 70~130초 사이에서 고른다
	wait_s=$((70 + RANDOM % 61))
	echo "  ${wait_s}초 동안 기록을 쌓습니다"
	sleep "$wait_s"
	read -r n_before _ <<<"$(probe_last "$A")"
	[ "${n_before:-0}" -ge 60 ] && ok "A 에 시험 기록 ${n_before}개" || no "시험 기록이 쌓이지 않음 (${n_before:-0})"

	step "A 의 전원을 갑자기 끔 (고장)"
	K=$(date +%s)
	on "$A" "sudo sh -c 'echo 1 > /proc/sys/kernel/sysrq; echo o > /proc/sysrq-trigger'" >/dev/null 2>&1 &
	killer=$!
	disown "$killer"
	sleep 3
	kill "$killer" 2>/dev/null
	echo "$K" >"$D/crash-at"
	sleep 5
	[ "$(code -m 5 "https://$A_ADDR/healthz")" != 200 ] && ok "A 가 답하지 않음" || no "A 가 아직 답함"

	step "B 에 묶음과 설정, 비밀값 사본을 두고 백업을 풂 (install.sh --restore --old-server-dead)"
	R0=$(date +%s)
	ver=$(basename "$BUNDLE" | sed -E 's/^campusmobility-(.*)-linux-[a-z0-9]+\.tar\.gz$/\1/')
	"${SCP[@]}" "$BUNDLE" "$B_CONF" "$D/secrets.env" "$D/backup.env" "$B:" || no "B 로 파일을 보내지 못함"
	on "$B" "set -e; sudo install -d -m 0755 /etc/campusmobility; sudo install -m 0600 secrets.env backup.env /etc/campusmobility/; rm -f secrets.env backup.env; tar xzf $(basename "$BUNDLE")"
	out=$(on "$B" "cd campusmobility-$ver && sudo ./install.sh ~/$(basename "$B_CONF") --restore --old-server-dead 2>&1; echo \"exit=\$?\"")
	R1=$(date +%s)
	printf '%s\n' "$out" | grep -E '백업을 풀었습니다|운영 서버 표시|기본 백업|앱이 준비|멈췄습니다|exit=' | sed 's/^/    /'
	printf '%s' "$out" | grep -q 'exit=0' && ok "B 에 설치하고 백업을 풂 ($((R1 - R0))초)" || no "B 에 설치하지 못함"
	if h=$(wait_https "$B_ADDR" 120); then
		H=$(date +%s)
		ok "B 가 이용자를 받음: 고장에서 $((H - K))초 ($(((H - K) / 60))분 $(((H - K) % 60))초, 기준 2시간)"
		[ $((H - K)) -le 7200 ] && ok "2시간 안에 복구" || no "2시간을 넘김"
	else
		no "B 가 이용자를 받지 못함"
	fi

	step "B 에서 확인"
	expect "운영 서버 표시가 B($b_name)" "$b_name" "$(active_of "$B")"
	read -r n_after last_at <<<"$(probe_last "$B")"
	loss=$((K - ${last_at:-0}))
	echo "  B 의 시험 기록 ${n_after}개, 마지막 기록은 고장 ${loss}초 전"
	[ "${n_after:-0}" -ge 60 ] && ok "A 의 기록이 B 에 있음" || no "B 에 A 의 기록이 거의 없음"
	[ "$loss" -le 60 ] && ok "잃은 기록 ${loss}초 (기준 1분 이하)" || no "잃은 기록이 ${loss}초 (기준 1분)"
	printf 'crash_at=%s restore_start=%s restore_end=%s healthy=%s lost_seconds=%s rows_before=%s rows_after=%s\n' \
		"$K" "$R0" "$R1" "${H:-}" "$loss" "$n_before" "$n_after" >"$D/crash-result.txt"
	expect "A 에서 등록한 관리자가 B 에서 인증 앱으로 로그인 (같은 비밀값 키)" 200 "$(admin_login "$B_ADDR")"
	tl=$(psql_on "$B" "SELECT timeline_id FROM pg_control_checkpoint()" postgres)
	[ "${tl:-1}" -gt 1 ] && ok "B 의 DB가 새 갈래(timeline $tl)로 이어 씀" || no "B 의 DB 갈래가 바뀌지 않음 ($tl)"
	out=$(ONLY=10 SSH_CONFIG=${SSH_CONFIG:-} "$(dirname "$0")/check.sh" "$B" "$B_ADDR" "$ADMIN_PORT" 2>&1)
	printf '%s\n' "$out" | grep -E '^  (통과|실패)' | sed 's/^/  B /'
	printf '%s' "$out" | grep -q '^  실패' && no "B 의 백업 확인에 실패가 있음" || ok "B 도 1분마다 백업함 (위 확인)"
	if [ -n "${STORE_SSH:-}" ]; then
		tag=$(cat "$D/tag")
		hits=$(on "$STORE_SSH" "sudo grep -rlF '$tag' /srv/versitygw/data 2>/dev/null | wc -l" | tr -d ' ')
		expect "저장소의 파일에 시험 글자가 보이지 않음 (암호화)" 0 "$hits"
	fi
	done_
	;;
returned)
	A=${1:?A ssh} A_ADDR=${2:?A 주소}
	step "다시 켜진 옛 서버 A 가 스스로 쉬는지"
	for _ in $(seq 1 60); do on "$A" true 2>/dev/null && break; sleep 3; done
	on "$A" true && ok "A 에 들어감" || { no "A 에 들어가지 못함"; done_; }
	a_name=$(server_name "$A")
	for _ in $(seq 1 45); do on "$A" 'test -e /var/lib/campusmobility/standby' && break; sleep 2; done
	on "$A" 'test -e /var/lib/campusmobility/standby' && ok "A 에 쉬는 표시가 생김" || no "A 에 쉬는 표시가 없음"
	expect "A 의 앱은 꺼져 있음" inactive "$(on "$A" 'systemctl is-active campusmobility')"
	[ "$(code -m 5 "https://$A_ADDR/healthz")" != 200 ] && ok "A 는 이용자를 받지 않음" || no "A 가 이용자를 받음"
	active=$(active_of "$A")
	[ "$active" != "$a_name" ] && ok "운영 서버 표시는 그대로 다른 서버($active)" || no "운영 서버 표시가 A 로 돌아감"
	out=$(on "$A" 'sudo -u postgres /usr/local/sbin/campusmobility-backup wal-push /nonexistent 2>&1; echo "exit=$?"')
	printf '%s' "$out" | grep -q '쉬는 서버' && ok "A 는 저장소에 기록을 올리지 않음" || no "A 가 기록을 올리려 함: $out"
	echo "  A 의 확인 기록:"
	on "$A" 'sudo journalctl -b -u campusmobility-guard --no-pager -o cat | grep -v "^Starting\|^Finished\|Deactivated\|Consumed\|pam_unix" | tail -4' | sed 's/^/    /'
	done_
	;;
handover)
	F=${1:?지금 서버 ssh} F_ADDR=${2:?주소} T=${3:?넘겨받을 서버 ssh} T_ADDR=${4:?주소}
	f_name=$(server_name "$F")
	t_name=$(server_name "$T")
	step "확인: $f_name 이 일하고 $t_name 은 쉬는 중"
	expect "운영 서버 표시가 $f_name" "$f_name" "$(active_of "$F")"
	on "$T" 'test -e /var/lib/campusmobility/standby' && ok "$t_name 은 쉬는 서버" || no "$t_name 이 쉬는 서버가 아님"
	[ "$fail" = 0 ] || done_
	[ -f "$D/tag" ] || printf 'drill-plaintext-%s' "$(openssl rand -hex 6)" >"$D/tag"
	writer_start "$F"
	sleep 20
	writer_stop "$F"
	read -r n_from last_from <<<"$(probe_last "$F")"
	echo "  $f_name 의 시험 기록 ${n_from}개 (쓰기를 멈춘 직후, 아직 저장소에 다 올라가지 않았을 수 있음)"

	step "$t_name 에서 install.sh --restore (둘 다 살아 있음: $f_name 이 앱을 끄고 마지막 기록을 올리기를 기다림)"
	S0=$(date +%s)
	out=$(on "$T" 'sudo /opt/campusmobility/current/install.sh --restore 2>&1; echo "exit=$?"')
	S1=$(date +%s)
	printf '%s\n' "$out" | grep -E '기다립니다|마지막 기록|백업을 풀었습니다|운영 서버 표시|앱이 준비|멈췄습니다|exit=' | sed 's/^/    /'
	printf '%s' "$out" | grep -q 'exit=0' && ok "$t_name 이 넘겨받음 ($((S1 - S0))초)" || no "$t_name 이 넘겨받지 못함"
	wait_https "$T_ADDR" 120 >/dev/null && ok "$t_name 이 이용자를 받음 (시작에서 $(($(date +%s) - S0))초)" || no "$t_name 이 이용자를 받지 못함"
	read -r n_to last_to <<<"$(probe_last "$T")"
	expect "잃은 기록 없음 (시험 기록 수와 마지막 시각이 같음)" "$n_from $last_from" "$n_to $last_to"
	expect "운영 서버 표시가 $t_name" "$t_name" "$(active_of "$T")"
	on "$F" 'test -e /var/lib/campusmobility/standby' && ok "$f_name 은 쉬는 서버가 됨" || no "$f_name 에 쉬는 표시가 없음"
	expect "$f_name 의 앱은 꺼짐" inactive "$(on "$F" 'systemctl is-active campusmobility')"
	[ "$(code -m 5 "https://$F_ADDR/healthz")" != 200 ] && ok "$f_name 은 이용자를 받지 않음" || no "$f_name 이 아직 이용자를 받음"
	[ -f "$D/admin-id" ] && expect "시험 관리자가 $t_name 에서 로그인" 200 "$(admin_login "$T_ADDR")"
	done_
	;;
cleanup)
	H=${1:?일하는 서버 ssh}
	step "시험이 남긴 것을 치움: 시험 관리자 막기, 시험 DB 지우기, 이 PC의 사본 지우기"
	on "$H" 'sudo systemctl stop campusmobility-drill-writer 2>/dev/null; for id in $(sudo campusmobility-admin list | awk "/^drill[0-9]+ .*사용 중/ {print \$1}"); do sudo campusmobility-admin disable "$id" >/dev/null; done; sudo -u postgres psql -X -q -c "SET client_min_messages = warning" -c "DROP DATABASE IF EXISTS drill"; sudo rm -f /var/lib/campusmobility/drill-writer.sh'
	expect "사용 중인 시험 관리자가 없음" 0 "$(on "$H" 'sudo campusmobility-admin list' | grep -c '^drill[0-9]* .*사용 중')"
	expect "시험 DB가 없음" 0 "$(on "$H" "sudo -u postgres psql -X -At -c \"SELECT count(*) FROM pg_database WHERE datname = 'drill'\"")"
	rm -f "$D"/secrets.env "$D"/backup.env "$D"/admin-id "$D"/admin-password "$D"/admin-totp "$D"/tag
	expect "이 PC의 비밀값 사본과 시험 관리자 비밀번호를 지움" 0 "$(find "$D" -type f \( -name '*.env' -o -name 'admin-*' \) | wc -l | tr -d ' ')"
	done_
	;;
esac
