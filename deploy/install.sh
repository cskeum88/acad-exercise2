#!/usr/bin/env bash
# 캠퍼스 이동수단 서버 설치 (9-2단계, docs/implementation-plan.md)
#
#   처음:          sudo ./install.sh server.conf
#   새 버전:       새 묶음을 풀고 그 안에서 sudo ./install.sh   (/etc/campusmobility/server.conf 를 읽는다)
#   설정을 바꾼 뒤: sudo /opt/campusmobility/current/install.sh
#   다른 서버에 복구: secrets.env 와 backup.env 사본을 /etc/campusmobility/ 에 두고
#                   sudo ./install.sh server.conf --restore [--old-server-dead]   (README 8장)
#
# 빈 Ubuntu 26.04 서버에 PostgreSQL 18, Caddy(https), 앱(systemd), 서버 방화벽, 백업(WAL-G)을 설치하고 켠다.
# 몇 번을 실행해도 같은 결과가 된다. 새 버전의 묶음에서 실행하면 앱을 바꾸고, 새 앱이 상태 확인을
# 통과하지 못하면 이전 버전으로 되돌린다.
#
# 이 스크립트가 맡는 것: 서버 방화벽 규칙 전부, /etc/caddy/Caddyfile, /etc/campusmobility/app.env.
# 손으로 고친 내용은 다음 실행 때 지워진다. 바꾸려면 server.conf 를 고친다.
# 손대지 않는 것: /etc/campusmobility/secrets.env 와 backup.env (처음 한 번 만든다), 요금 규칙·공휴일·약관
# 파일 (없을 때만 둔다), DB의 데이터 (--restore 일 때만 백업으로 바꾸고, 이전 DB는 옆에 남긴다).

set -Eeuo pipefail
umask 022

HERE=$(cd "$(dirname "$0")" && pwd)
ETC=/etc/campusmobility
OPT=/opt/campusmobility
APP_USER=campusmobility
PG_VERSION=18
DB_NAME=campus
DB_URL="postgres:///${DB_NAME}?host=/var/run/postgresql&user=${APP_USER}"
PUBLIC_PORT=443
APP_PORT=8080
APP_ADMIN_PORT=8081
# Caddy 공식 저장소와 그 서명 키. Ubuntu 26.04 의 caddy 꾸러미는 2.6 으로 오래되어 공식 저장소를 쓴다.
# 받은 키의 지문이 이것과 다르면 설치를 멈춘다 (12-18 연습 서버에서 처음 받은 키)
CADDY_KEY_URL=https://dl.cloudsmith.io/public/caddy/stable/gpg.key
CADDY_REPO=https://dl.cloudsmith.io/public/caddy/stable/deb/debian
CADDY_SIGNER_FINGERPRINT=65760C51EDEA2017CEA2CA15155B6D79CA56EA34
# 백업 도구 WAL-G: 버전과 내려받은 파일의 확인값을 고정한다 (Ubuntu 24.04 용 빌드가 26.04 에서 돈다)
WALG_VERSION=v3.0.10
WALG_URL=https://github.com/wal-g/wal-g/releases/download/$WALG_VERSION/wal-g-pg-24.04-amd64.tar.gz
WALG_SHA256=03ead332e08282be8e57dc10762fd2c418ba6a38262f6e3d096252ef45339fd5
WALG=/usr/local/lib/campusmobility/wal-g
BACKUP=/usr/local/sbin/campusmobility-backup
STANDBY_FLAG=/var/lib/campusmobility/standby

say()  { printf '\n== %s\n' "$*"; }
note() { printf '   %s\n' "$*"; }
die()  { printf '\n설치를 멈췄습니다: %s\n' "$*" >&2; exit 1; }
trap 'die "${BASH_COMMAND} 줄에서 실패했습니다 (줄 ${LINENO})"' ERR

# ---------------------------------------------------------------------------
say "확인"

[ "$(id -u)" = 0 ] || die "sudo 로 실행하세요: sudo $0 $*"
. /etc/os-release
[ "${ID:-}" = ubuntu ] && [ "${VERSION_ID:-}" = 26.04 ] || die "Ubuntu 26.04 서버에만 설치합니다 (이 서버: ${PRETTY_NAME:-모름})"
[ -x "$HERE/campusmobility" ] || die "실행 파일이 없습니다: $HERE/campusmobility (make release 로 만든 묶음을 풀어서 실행하세요)"
want_arch=$(cat "$HERE/ARCH" 2>/dev/null || echo "?")
have_arch=$(dpkg --print-architecture)
[ "$want_arch" = "$have_arch" ] || die "이 묶음은 $want_arch 용입니다. 이 서버는 $have_arch 입니다 (make release RELEASE_ARCH=$have_arch)"
VERSION=$("$HERE/campusmobility" version)
[[ "$VERSION" =~ ^[A-Za-z0-9._-]+$ ]] || die "실행 파일의 버전을 읽을 수 없습니다: $VERSION"

CONF=$ETC/server.conf
RESTORE=false
OLD_DEAD=false
for a in "$@"; do
	case "$a" in
	--restore) RESTORE=true ;;
	--old-server-dead) OLD_DEAD=true ;;
	-*) die "모르는 선택입니다: $a (쓸 수 있는 것: --restore, --old-server-dead)" ;;
	*) CONF=$a ;;
	esac
done
[ "$OLD_DEAD" = false ] || [ "$RESTORE" = true ] || die "--old-server-dead 는 --restore 와 함께 씁니다"
[ -f "$CONF" ] || die "설정 파일이 없습니다: $CONF (server.conf.example 을 복사해 고친 뒤 sudo $0 server.conf)"

# 설정 파일은 실행하지 않고 읽기만 한다: KEY=값 줄만 받는다
declare -A C=()
while IFS= read -r line || [ -n "$line" ]; do
	line=${line%$'\r'}
	[[ "$line" =~ ^[[:space:]]*(#|$) ]] && continue
	[[ "$line" =~ ^([A-Z][A-Z0-9_]*)=(.*)$ ]] || die "$CONF: 읽을 수 없는 줄: $line"
	C[${BASH_REMATCH[1]}]=${BASH_REMATCH[2]}
done <"$CONF"

DOMAIN=${C[DOMAIN]:-}
TLS=${C[TLS]:-acme}
MODE=${C[MODE]:-demo}
OPERATORS=${C[OPERATORS]:-}
PUBLIC_FROM=${C[PUBLIC_FROM]:-}
ADMIN_PORT=${C[ADMIN_PORT]:-8443}
RESERVE_ANYTIME=${C[RESERVE_ANYTIME]:-false}
SERVER_NAME=${C[SERVER_NAME]:-$(hostname -s)}
BACKUP_S3_PREFIX=${C[BACKUP_S3_PREFIX]:-}
BACKUP_S3_ENDPOINT=${C[BACKUP_S3_ENDPOINT]:-}
BACKUP_S3_REGION=${C[BACKUP_S3_REGION]:-ap-northeast-2}

# 주소 검사는 python3 의 ipaddress 로 한다 (Ubuntu 서버에 늘 있다)
check_list() { # check_list 이름 값 [any 허용]
	python3 -I - "$@" <<'PY'
import ipaddress, sys
name, value = sys.argv[1], sys.argv[2]
allow_any = len(sys.argv) > 3
if allow_any and value == "any":
    sys.exit(0)
items = [v.strip() for v in value.split(",") if v.strip()]
if not items:
    sys.exit(f"{name} 가 비어 있습니다")
for v in items:
    try:
        n = ipaddress.ip_network(v, strict=False)
    except ValueError:
        sys.exit(f"{name}: {v!r} 는 주소나 주소 범위가 아닙니다")
    if n.prefixlen == 0:
        sys.exit(f"{name}: {v} 는 모든 주소입니다. 운영자 PC와 VPN만 적으세요")
PY
}
in_list() { # in_list 주소 목록: 주소가 목록 안에 있으면 0
	python3 -I - "$@" <<'PY'
import ipaddress, sys
addr = ipaddress.ip_address(sys.argv[1].split("%")[0])
nets = [ipaddress.ip_network(v.strip(), strict=False) for v in sys.argv[2].split(",") if v.strip()]
if getattr(addr, "ipv4_mapped", None):
    addr = addr.ipv4_mapped
sys.exit(0 if any(addr.version == n.version and addr in n for n in nets) else 1)
PY
}

[ -n "$DOMAIN" ] || die "DOMAIN 이 비어 있습니다"
[[ "$DOMAIN" =~ ^[A-Za-z0-9.-]+$ ]] || die "DOMAIN 은 도메인이나 IPv4 주소입니다: $DOMAIN"
case "$TLS" in acme|internal) ;; *) die "TLS 는 acme 나 internal 입니다: $TLS" ;; esac
DOMAIN_IS_IP=false
python3 -I -c 'import ipaddress,sys; ipaddress.ip_address(sys.argv[1])' "$DOMAIN" 2>/dev/null && DOMAIN_IS_IP=true
[ "$TLS" = internal ] || [ "$DOMAIN_IS_IP" = false ] || die "IP 주소($DOMAIN)에는 공인 인증서를 받지 않습니다. TLS=internal 로 하거나 도메인을 적으세요"
case "$MODE" in demo|production) ;; *) die "MODE 는 demo 나 production 입니다: $MODE" ;; esac
# 운영은 실제 PG·제조사·학교 인증과 그 비밀키가 있어야 켜진다. 실제 연동(10단계)에서 이 줄을 지우고
# 그 비밀키를 secrets.env 에 더하는 방법을 README 에 적는다
[ "$MODE" = demo ] || die "운영(MODE=production)은 실제 연동(10단계)을 마친 뒤에 씁니다. 그 전까지는 MODE=demo 입니다"
err=$(check_list OPERATORS "$OPERATORS" 2>&1) || die "$err"
if [ "$MODE" = demo ] && [ -z "$PUBLIC_FROM" ]; then
	die "시연용(MODE=demo)은 PUBLIC_FROM 을 적어야 합니다: 들어올 사람의 주소, 누구나 들어와도 되면 any"
fi
PUBLIC_FROM=${PUBLIC_FROM:-any}
err=$(check_list PUBLIC_FROM "$PUBLIC_FROM" any 2>&1) || die "$err"
[[ "$ADMIN_PORT" =~ ^[0-9]+$ ]] && [ "$ADMIN_PORT" -ge 1024 ] && [ "$ADMIN_PORT" -le 65535 ] \
	&& [ "$ADMIN_PORT" != "$APP_PORT" ] && [ "$ADMIN_PORT" != "$APP_ADMIN_PORT" ] \
	|| die "ADMIN_PORT 는 1024~65535 의 번호이고 $APP_PORT, $APP_ADMIN_PORT 가 아니어야 합니다: $ADMIN_PORT"
case "$RESERVE_ANYTIME" in true|false) ;; *) die "RESERVE_ANYTIME 은 true 나 false 입니다" ;; esac
[ "$MODE" = demo ] || [ "$RESERVE_ANYTIME" = false ] || die "RESERVE_ANYTIME 은 시연용에서만 씁니다"
[[ "$SERVER_NAME" =~ ^[a-z0-9][a-z0-9-]{0,62}$ ]] || die "SERVER_NAME 은 영문 소문자, 숫자, - 로 씁니다: $SERVER_NAME"
if [ -n "$BACKUP_S3_PREFIX" ]; then
	[[ "$BACKUP_S3_PREFIX" =~ ^s3://[a-z0-9][a-z0-9.-]{1,62}(/[A-Za-z0-9._-]+)*$ ]] || die "BACKUP_S3_PREFIX 는 s3://저장공간/폴더 입니다: $BACKUP_S3_PREFIX"
	[ -z "$BACKUP_S3_ENDPOINT" ] || [[ "$BACKUP_S3_ENDPOINT" =~ ^https?://[A-Za-z0-9.-]+(:[0-9]+)?$ ]] || die "BACKUP_S3_ENDPOINT 는 http(s)://주소[:포트] 입니다 (AWS 이면 비웁니다): $BACKUP_S3_ENDPOINT"
	[[ "$BACKUP_S3_REGION" =~ ^[a-z0-9-]+$ ]] || die "BACKUP_S3_REGION 이 맞지 않습니다: $BACKUP_S3_REGION"
fi
if [ "$RESTORE" = true ]; then
	[ -n "$BACKUP_S3_PREFIX" ] || die "--restore 는 백업 저장소(BACKUP_S3_PREFIX)를 적어야 씁니다"
	# 복구한 DB는 처음 서버의 키로 암호화한 값(인증 앱 비밀값)을 담고 있고, PG·제조사는 처음 서버의 서명 키로 통보한다
	grep -q '^ADMIN_SECRET_KEY=.' "$ETC/secrets.env" 2>/dev/null || die "복구할 때는 처음 서버의 secrets.env 사본을 $ETC/secrets.env 에 먼저 두세요"
	grep -q '^BACKUP_SECRET_KEY=.' "$ETC/backup.env" 2>/dev/null || die "복구할 때는 처음 서버의 backup.env 사본을 $ETC/backup.env 에 먼저 두세요"
fi

# 방화벽을 켠 뒤에도 운영자가 SSH로 다시 들어올 수 있는지 먼저 본다.
# sshd 가 받는 포트를 열고, 지금 SSH로 들어와 있는 모든 주소가 OPERATORS 안에 있어야 한다.
# (sudo 는 SSH_CONNECTION 을 지우므로 서버의 연결 목록에서 찾는다)
SSH_PORTS=$(sshd -T 2>/dev/null | awk '$1 == "port" { print $2 }' | sort -u | tr '\n' ' ')
SSH_PORTS=${SSH_PORTS:-22}
for p in $SSH_PORTS; do
	for peer in $(ss -Htn state established "( sport = :$p )" | awk '{ print $4 }' | sed -E 's/:[0-9]+$//; s/^\[//; s/\]$//' | sort -u); do
		in_list "$peer" "$OPERATORS" || die "지금 SSH로 들어와 있는 주소($peer)가 OPERATORS 에 없습니다. 방화벽을 켜면 그 주소에서 다시 들어올 수 없습니다"
	done
done

note "버전 $VERSION, 주소 https://$DOMAIN (관리자 :$ADMIN_PORT), 인증서 $TLS, 동작 $MODE, 서버 이름 $SERVER_NAME"
if [ -n "$BACKUP_S3_PREFIX" ]; then note "백업 $BACKUP_S3_PREFIX${BACKUP_S3_ENDPOINT:+ ($BACKUP_S3_ENDPOINT)}$([ "$RESTORE" = true ] && echo ', 백업에서 복구')"; fi

# ---------------------------------------------------------------------------
say "꾸러미 설치 (PostgreSQL $PG_VERSION, Caddy, 방화벽)"

export DEBIAN_FRONTEND=noninteractive NEEDRESTART_SUSPEND=1
log=/var/log/campusmobility-install.log
apt_quiet() { # 꾸러미 설치의 긴 출력은 기록 파일에만 남긴다
	apt-get -o Dpkg::Use-Pty=0 -q "$@" >>"$log" 2>&1 || { tail -20 "$log" >&2; die "apt-get $* 이 실패했습니다 (전체 기록: $log)"; }
}
apt_quiet update
apt_quiet install -y ca-certificates chrony curl gnupg openssl ufw "postgresql-$PG_VERSION"

keyring=/usr/share/keyrings/caddy-stable-archive-keyring.gpg
if [ ! -s "$keyring" ]; then
	tmp=$(mktemp -d)
	curl -fsSL --proto '=https' --tlsv1.2 "$CADDY_KEY_URL" -o "$tmp/caddy.key"
	gpg --batch --quiet --dearmor -o "$tmp/caddy.gpg" "$tmp/caddy.key"
	got=$(gpg --batch --quiet --with-colons --show-keys "$tmp/caddy.gpg" | awk -F: '$1=="fpr" && !n {print $10; n=1}')
	if [ "$got" != "$CADDY_SIGNER_FINGERPRINT" ]; then
		die "Caddy 저장소의 서명 키가 예상과 다릅니다 ($got). 확인하기 전에는 설치하지 않습니다"
	fi
	install -m 0644 "$tmp/caddy.gpg" "$keyring"
	rm -rf "$tmp"
	note "Caddy 저장소 키: $got"
fi
echo "deb [signed-by=$keyring] $CADDY_REPO any-version main" >/etc/apt/sources.list.d/caddy-stable.list
apt_quiet update
apt_quiet install -y caddy
if [ -n "$BACKUP_S3_PREFIX" ] && ! "$WALG" --version 2>/dev/null | grep -q "version $WALG_VERSION"; then
	[ "$have_arch" = amd64 ] || die "백업 도구(WAL-G)는 amd64 용만 고정해 두었습니다. 이 서버는 $have_arch 입니다"
	tmp=$(mktemp -d)
	curl -fsSL --proto '=https' --tlsv1.2 "$WALG_URL" -o "$tmp/walg.tgz"
	echo "$WALG_SHA256  $tmp/walg.tgz" | sha256sum -c --quiet - || die "내려받은 WAL-G 의 확인값이 다릅니다. 설치하지 않습니다"
	tar -xzf "$tmp/walg.tgz" -C "$tmp"
	install -D -m 0755 "$tmp/wal-g-pg-24.04-amd64" "$WALG"
	rm -rf "$tmp"
fi
note "$(psql --version), $(caddy version | cut -d' ' -f1)$([ -n "$BACKUP_S3_PREFIX" ] && printf ', WAL-G %s' "$WALG_VERSION")"

# ---------------------------------------------------------------------------
say "시계"

# 앱의 시간 규칙(결제 확인 3분, 예약 10분, 인증 앱 30초, 결제 대조)은 서버 시계가 맞아야 지켜진다.
# Ubuntu 26.04 는 chrony 로 시계를 맞추는데, 시계가 크게 틀리면 처음 켤 때만 바로 맞추고 그 뒤에는
# 아주 천천히 맞춘다. 서버(특히 가상 머신)가 멈췄다 깨어나 1초 넘게 틀리면 언제든 바로 맞추게 한다
install -d -m 0755 /etc/chrony/conf.d
printf '%s\n' "# install.sh 가 둔다: 1초 넘게 틀리면 언제든 바로 맞춘다" "makestep 1 -1" >/etc/chrony/conf.d/campusmobility.conf
systemctl enable --quiet chrony
systemctl restart chrony
if chronyc -n waitsync 12 1 0 5 >/dev/null 2>&1; then
	note "시계가 맞습니다 ($(chronyc -n tracking | awk -F': ' '/^Reference ID/ { print $2 }'))"
else
	note "시계를 아직 맞추지 못했습니다. 학교망이 바깥 시계 서버(NTP)를 막으면 학교 시계 서버를 /etc/chrony/sources.d/ 에 적으세요 (chronyc sources 로 확인)"
fi

# ---------------------------------------------------------------------------
say "앱 계정과 DB"

if ! id "$APP_USER" >/dev/null 2>&1; then
	useradd --system --home-dir /nonexistent --no-create-home --shell /usr/sbin/nologin "$APP_USER"
fi
systemctl enable --quiet --now "postgresql@$PG_VERSION-main"
for _ in $(seq 1 30); do
	runuser -u postgres -- pg_isready -q && break
	sleep 1
done
runuser -u postgres -- pg_isready -q || die "PostgreSQL 이 켜지지 않습니다 (journalctl -u postgresql@$PG_VERSION-main)"
# 앱은 이 서버 안에서 유닉스 소켓으로만 접속하고, 같은 이름의 리눅스 계정으로 확인한다(peer). 비밀번호가 없다
pg() { runuser -u postgres -- psql -X -q -v ON_ERROR_STOP=1 -At "$@"; }
[ "$(pg -c "SELECT 1 FROM pg_roles WHERE rolname = '$APP_USER'")" = 1 ] || pg -c "CREATE ROLE $APP_USER LOGIN"
[ "$(pg -c "SELECT 1 FROM pg_database WHERE datname = '$DB_NAME'")" = 1 ] || pg -c "CREATE DATABASE $DB_NAME OWNER $APP_USER"
note "DB $DB_NAME (소유: $APP_USER)"

pg_ready() {
	for _ in $(seq 1 30); do
		runuser -u postgres -- pg_isready -q && return 0
		sleep 1
	done
	return 1
}

# ---------------------------------------------------------------------------
say "백업과 운영 서버 표시"

install -d -m 0755 /var/lib/campusmobility "$ETC"
pgconf=/etc/postgresql/$PG_VERSION/main/conf.d/campusmobility-backup.conf
pgdropin=/etc/systemd/system/postgresql@$PG_VERSION-main.service.d/campusmobility-backup.conf
STANDBY=false
if [ -z "$BACKUP_S3_PREFIX" ]; then
	note "백업이 꺼져 있습니다 (server.conf 의 BACKUP_S3_PREFIX). 실제 서버에서는 반드시 켭니다"
	systemctl disable --quiet --now campusmobility-guard.timer campusmobility-basebackup.timer campusmobility-guard.service 2>/dev/null || true
	rm -f "$STANDBY_FLAG"
	if [ -f "$pgdropin" ]; then
		rm -f "$pgdropin"
		systemctl daemon-reload
	fi
	if [ -f "$pgconf" ]; then
		rm -f "$pgconf"
		systemctl restart "postgresql@$PG_VERSION-main"
		pg_ready || die "PostgreSQL 이 다시 켜지지 않습니다"
	fi
else
	install -m 0755 "$HERE/backup.sh" "$BACKUP"
	backup_env=$ETC/backup.env
	touch "$backup_env"
	chown root:postgres "$backup_env"
	chmod 0640 "$backup_env"
	grep -q '^BACKUP_ACCESS_KEY_ID=.' "$backup_env" && grep -q '^BACKUP_SECRET_ACCESS_KEY=.' "$backup_env" \
		|| die "백업 저장소의 서버용 키를 $backup_env 에 적으세요: BACKUP_ACCESS_KEY_ID=..., BACKUP_SECRET_ACCESS_KEY=... (읽기와 올리기만 되고 지우기는 안 되는 키)"
	{
		echo "# install.sh 가 server.conf 로 만든다. 직접 고치지 않는다"
		echo "SERVER_NAME=$SERVER_NAME"
		echo "BACKUP_S3_PREFIX=$BACKUP_S3_PREFIX"
		echo "BACKUP_S3_REGION=$BACKUP_S3_REGION"
		[ -z "$BACKUP_S3_ENDPOINT" ] || echo "BACKUP_S3_ENDPOINT=$BACKUP_S3_ENDPOINT"
	} >"$ETC/backup.conf.new"
	chown root:postgres "$ETC/backup.conf.new"
	chmod 0640 "$ETC/backup.conf.new"
	mv "$ETC/backup.conf.new" "$ETC/backup.conf"

	# 암호화 키: 저장소가 비어 있을 때만 새로 만든다. 이미 백업이 있으면 그 백업을 만든 키가 있어야 한다
	if ! grep -q '^BACKUP_SECRET_KEY=.' "$backup_env"; then
		rc=0
		"$BACKUP" has-backups || rc=$?
		case "$rc" in
		0) die "이 저장소에는 이미 백업이 있습니다. 그 백업을 만든 서버의 backup.env 사본(BACKUP_SECRET_KEY)을 $backup_env 에 두세요" ;;
		1) ;;
		*) die "백업 저장소에 닿지 않습니다 ($BACKUP_S3_PREFIX${BACKUP_S3_ENDPOINT:+, $BACKUP_S3_ENDPOINT})" ;;
		esac
		printf 'BACKUP_SECRET_KEY=%s\n' "$(openssl rand -base64 32)" >>"$backup_env"
		note "백업 암호화 키를 만들었습니다. $backup_env 의 사본을 서버 밖에 두세요 (잃으면 백업을 풀 수 없습니다)"
	fi
	"$BACKUP" key-check || die "백업 암호화 키를 확인하지 못했습니다"

	# 이 서버가 일할 차례인가: 아니면(쉬는 서버, 또는 백업을 풀기 전) 이 서버의 DB 기록을 저장소에 올리지 않는다
	if [ "$RESTORE" = true ]; then
		active=$("$BACKUP" active) || die "백업 저장소에 닿지 않습니다"
		if [ "$active" = "$SERVER_NAME" ] && [ ! -e "$STANDBY_FLAG" ]; then
			die "이 서버($SERVER_NAME)가 지금 일하는 서버입니다. --restore 는 다른 서버에서 넘겨받을 때 씁니다 (이 서버의 최신 기록을 덮지 않게 멈춥니다)"
		fi
		[ -e "$STANDBY_FLAG" ] || printf '%s\n' "백업을 풀기 전 ($(date -Is))" >"$STANDBY_FLAG"
	else
		rc=0
		"$BACKUP" claim-if-free >/dev/null || rc=$?
		case "$rc" in
		0) note "운영 서버 표시: $SERVER_NAME (이 서버가 일합니다)" ;;
		3)
			active=$("$BACKUP" active 2>/dev/null || true)
			systemctl stop campusmobility 2>/dev/null || true
			[ -e "$STANDBY_FLAG" ] || printf '%s\n' "운영 서버 표시: $active (설치할 때)" >"$STANDBY_FLAG"
			STANDBY=true
			note "운영 서버 표시가 ${active:-다른 서버} 입니다. 이 서버는 쉬는 서버로 두고 앱을 켜지 않습니다"
			note "이 서버가 일하게 하려면 백업을 풀어 넘겨받습니다: sudo ./install.sh --restore"
			;;
		*) die "백업 저장소에 닿지 않습니다" ;;
		esac
	fi

	# PostgreSQL 18 은 정상 종료 뒤 다시 켜지면 첫 체크포인트(5분 뒤)까지 archive_timeout 이 돌지 않는다
	# (연습 서버에서 확인: 다시 켠 직후의 기록이 5분 동안 올라가지 않음). 켜진 직후 체크포인트를 한 번 해서 처음부터 50초마다 닫게 한다
	install -d -m 0755 "$(dirname "$pgdropin")"
	printf '%s\n' "# install.sh 가 둔다 (9-3 백업). 직접 고치지 않는다" "[Service]" \
		"ExecStartPost=-$(command -v runuser) -u postgres -- $(command -v psql) -X -q -c CHECKPOINT" >"$pgdropin.new"
	if cmp -s "$pgdropin.new" "$pgdropin"; then
		rm -f "$pgdropin.new"
	else
		mv "$pgdropin.new" "$pgdropin"
		systemctl daemon-reload
	fi

	# PostgreSQL 이 바뀐 기록을 50초 안에 저장소로 올린다: 잃는 기록이 1분을 넘지 않게 (올리는 시간 포함)
	printf '%s\n' "# install.sh 가 둔다 (9-3 백업). 직접 고치지 않는다" \
		"archive_mode = on" \
		"archive_command = '$BACKUP wal-push %p'" \
		"archive_timeout = 50" \
		"restore_command = '$BACKUP wal-fetch %f %p'" >"$pgconf.new"
	chmod 0644 "$pgconf.new"
	if cmp -s "$pgconf.new" "$pgconf"; then
		rm -f "$pgconf.new"
	else
		mv "$pgconf.new" "$pgconf"
		systemctl restart "postgresql@$PG_VERSION-main"
		pg_ready || die "PostgreSQL 이 다시 켜지지 않습니다 (journalctl -u postgresql@$PG_VERSION-main)"
		note "PostgreSQL 이 바뀐 기록을 50초 안에 올리도록 했습니다"
	fi
	runuser -u postgres -- psql -X -q -c CHECKPOINT >/dev/null || true

	for u in campusmobility-guard.service campusmobility-guard.timer campusmobility-basebackup.service campusmobility-basebackup.timer; do
		install -m 0644 "$HERE/$u" "/etc/systemd/system/$u"
	done
	systemctl daemon-reload
	systemctl enable --quiet campusmobility-guard.service
	systemctl enable --quiet --now campusmobility-guard.timer campusmobility-basebackup.timer

	if [ "$RESTORE" = true ]; then
		restore_args=()
		[ "$OLD_DEAD" = false ] || restore_args+=(--old-server-dead)
		"$BACKUP" restore "${restore_args[@]}" || die "백업을 풀지 못했습니다 (sudo campusmobility-backup status)"
	fi

fi
if [ -n "$BACKUP_S3_PREFIX" ] && [ "$STANDBY" = false ] && ! "$BACKUP" has-base-backup; then
	"$BACKUP" base-backup >/dev/null 2>&1 && note "첫 기본 백업을 올렸습니다" || die "첫 기본 백업을 올리지 못했습니다 (sudo campusmobility-backup base-backup)"
fi

# ---------------------------------------------------------------------------
say "설정과 비밀값 ($ETC)"

install -d -m 0755 "$ETC"
if [ "$(readlink -f "$CONF")" != "$ETC/server.conf" ]; then
	install -m 0600 "$CONF" "$ETC/server.conf"
	note "설정을 $ETC/server.conf 에 두었습니다. 다음부터는 그 파일을 고칩니다"
fi

# 비밀값: 처음 한 번만 만든다. 바꾸면 안 되는 것이 있다(ADMIN_SECRET_KEY 를 바꾸면 인증 앱을 모두 다시 등록)
secrets=$ETC/secrets.env
touch "$secrets"
chown root:"$APP_USER" "$secrets"
chmod 0640 "$secrets"
add_secret() { # add_secret 이름 값: 없을 때만 더한다
	grep -q "^$1=" "$secrets" || printf '%s=%s\n' "$1" "$2" >>"$secrets"
}
add_secret ADMIN_SECRET_KEY "$(openssl rand -base64 32)"
add_secret PG_HOOK_SECRET "$(openssl rand -base64 48)"
add_secret VENDOR_HOOK_SECRET "$(openssl rand -base64 48)"
if [ "$MODE" = demo ]; then
	add_secret DEMO_PASSWORD "$(openssl rand -base64 12 | tr -d '/+=')"
fi

# 요금 규칙, 공휴일, 약관: 운영자가 고치는 파일이라 없을 때만 둔다. 묶음의 것과 다르면 알린다
for f in fee-rules.json holidays.json legal-documents.json; do
	if [ ! -f "$ETC/$f" ]; then
		install -m 0644 "$HERE/config/$f" "$ETC/$f"
	elif ! cmp -s "$HERE/config/$f" "$ETC/$f"; then
		note "$ETC/$f 는 이 버전의 기본 파일과 다릅니다. 그대로 둡니다 (비교: diff $HERE/config/$f $ETC/$f)"
	fi
done

app_env=$ETC/app.env
{
	echo "# install.sh 가 server.conf 로 만든다. 직접 고치지 않는다"
	if [ "$MODE" = demo ]; then
		echo "APP_ENV=development"
		echo "ADAPTERS=mock"
		echo "ADAPTER_ADMINOTP=real"
		echo "RESERVE_ANYTIME=$RESERVE_ANYTIME"
	else
		echo "APP_ENV=production"
		echo "ADAPTERS=real"
	fi
	echo "LISTEN_ADDR=127.0.0.1:$APP_PORT"
	echo "ADMIN_LISTEN_ADDR=127.0.0.1:$APP_ADMIN_PORT"
	echo "DATABASE_URL=$DB_URL"
	echo "PUBLIC_BASE_URL=https://$DOMAIN"
	echo "ADMIN_ALLOW_CIDRS=$OPERATORS"
	echo "TRUSTED_PROXIES=127.0.0.1,::1"
	echo "FEE_RULES_FILE=$ETC/fee-rules.json"
	echo "HOLIDAYS_FILE=$ETC/holidays.json"
	echo "LEGAL_DOCUMENTS_FILE=$ETC/legal-documents.json"
} >"$app_env.new"
chmod 0644 "$app_env.new"
mv "$app_env.new" "$app_env"

# ---------------------------------------------------------------------------
say "앱 버전 $VERSION"

install -d -m 0755 "$OPT" "$OPT/releases"
dest=$OPT/releases/$VERSION
if [ -d "$dest" ] && ! cmp -s "$HERE/campusmobility" "$dest/campusmobility"; then
	die "같은 버전($VERSION)이 이미 다른 내용으로 설치되어 있습니다. 새로 빌드하세요"
fi
if [ ! -d "$dest" ]; then
	rm -rf -- "$dest.tmp"
	install -d -m 0755 "$dest.tmp"
	# 묶음 전체를 둔다: 설정을 바꾼 뒤 sudo /opt/campusmobility/current/install.sh 로 다시 실행할 수 있게
	install -m 0755 "$HERE/campusmobility" "$HERE/install.sh" "$HERE/backup.sh" "$dest.tmp/"
	install -m 0644 "$HERE/README.md" "$HERE/ARCH" "$HERE/server.conf.example" "$HERE"/campusmobility*.service "$HERE"/campusmobility*.timer "$dest.tmp/"
	install -d -m 0755 "$dest.tmp/config"
	install -m 0644 "$HERE"/config/*.json "$dest.tmp/config/"
	mv "$dest.tmp" "$dest"
fi
previous=$(readlink "$OPT/current" 2>/dev/null || true)
ln -sfn "releases/$VERSION" "$OPT/current.new"
mv -T "$OPT/current.new" "$OPT/current"

cat >/usr/local/sbin/campusmobility-admin <<EOF
#!/bin/sh
# 관리자 계정 명령. 예: sudo campusmobility-admin add kim 김운영   (목록: sudo campusmobility-admin list)
[ "\$(id -u)" = 0 ] || { echo "sudo 로 실행하세요: sudo campusmobility-admin \$*" >&2; exit 1; }
exec runuser -u $APP_USER -- env DATABASE_URL='$DB_URL' $OPT/current/campusmobility admin "\$@"
EOF
chmod 0755 /usr/local/sbin/campusmobility-admin

install -m 0644 "$HERE/campusmobility.service" /etc/systemd/system/campusmobility.service
systemctl daemon-reload
systemctl enable --quiet campusmobility

health() { # 앱이 이용자를 받을 수 있으면 0
	[ "$(curl -s -o /dev/null -w '%{http_code}' -m 3 "http://127.0.0.1:$APP_PORT/healthz")" = 200 ]
}
wait_health() {
	for _ in $(seq 1 90); do
		health && return 0
		sleep 1
	done
	return 1
}

if [ "$STANDBY" = true ]; then
	note "쉬는 서버라 앱을 켜지 않습니다"
# 같은 버전이어도 다시 켠다: 설정이 바뀌었을 수 있다. 켜지기를 기다리는 것은 아래 상태 확인이 한다
elif ! { systemctl restart --no-block campusmobility && wait_health; }; then
	journalctl -u campusmobility -n 30 --no-pager >&2 || true
	if [ -n "$previous" ] && [ "$previous" != "releases/$VERSION" ] && [ -x "$OPT/$previous/campusmobility" ]; then
		ln -sfn "$previous" "$OPT/current.new"
		mv -T "$OPT/current.new" "$OPT/current"
		systemctl restart --no-block campusmobility
		rm -rf -- "$dest" # 켜지지 않은 버전은 남기지 않는다 (같은 묶음으로 고친 뒤 다시 설치할 수 있게)
		wait_health && die "새 버전 $VERSION 이 90초 안에 준비되지 않아 이전 버전(${previous#releases/})으로 되돌렸습니다. 위 기록을 보세요"
		die "새 버전이 준비되지 않아 이전 버전으로 되돌렸지만, 이전 버전도 준비되지 않습니다. journalctl -u campusmobility 를 보세요"
	fi
	die "앱이 90초 안에 준비되지 않습니다. 위 기록을 보세요 (journalctl -u campusmobility)"
else
	note "앱이 준비되었습니다 (http://127.0.0.1:$APP_PORT/healthz)"
fi

# 오래된 버전은 최근 셋만 남긴다
ls -1dt "$OPT"/releases/*/ 2>/dev/null | tail -n +4 | while read -r old; do
	[ "$(readlink -f "$old")" = "$(readlink -f "$OPT/current")" ] || rm -rf -- "$old"
done

# ---------------------------------------------------------------------------
say "Caddy (https)"

site=$DOMAIN
tls_line=""
hsts=""
global_tls=""
if [ "$TLS" = internal ]; then
	tls_line="	tls internal"
	global_tls="	skip_install_trust"
else
	hsts='	header Strict-Transport-Security "max-age=31536000"'
fi
caddyfile=/etc/caddy/Caddyfile
[ -f "$caddyfile.orig" ] || { [ -f "$caddyfile" ] && cp -p "$caddyfile" "$caddyfile.orig"; } || true
cat >"$caddyfile.new" <<EOF
# install.sh 가 server.conf 로 만든다. 직접 고치지 않는다.
# 이용자 화면은 https://$site, 관리자 화면은 https://$site:$ADMIN_PORT
# 앱은 이 서버 안(127.0.0.1)에서만 받는다. 앱이 다시 켜지는 몇 초 동안은 요청을 붙잡아 두었다가 넘긴다
{
	servers {
		protocols h1 h2
	}
$global_tls
}

(app) {
	header -Server
$hsts
}

https://$site {
$tls_line
	import app
	encode zstd gzip
	reverse_proxy 127.0.0.1:$APP_PORT {
		lb_try_duration 10s
		lb_try_interval 250ms
	}
}

https://$site:$ADMIN_PORT {
$tls_line
	import app
	reverse_proxy 127.0.0.1:$APP_ADMIN_PORT {
		lb_try_duration 10s
		lb_try_interval 250ms
	}
}
EOF
caddy fmt --overwrite "$caddyfile.new" >/dev/null 2>&1 || true
caddy validate --adapter caddyfile --config "$caddyfile.new" >/dev/null 2>&1 || {
	caddy validate --adapter caddyfile --config "$caddyfile.new" >&2 || true
	die "Caddy 설정이 맞지 않습니다"
}
mv "$caddyfile.new" "$caddyfile"
systemctl enable --quiet caddy
systemctl reload-or-restart caddy

# ---------------------------------------------------------------------------
say "서버 방화벽"

# 규칙은 모두 이 스크립트가 정한다: 지우고 다시 만든다
ufw --force reset >/dev/null
ufw default deny incoming >/dev/null
ufw default allow outgoing >/dev/null
ufw default deny routed >/dev/null
if [ "$PUBLIC_FROM" = any ]; then
	ufw allow "$PUBLIC_PORT/tcp" comment "campusmobility users" >/dev/null
else
	IFS=, read -ra from <<<"$PUBLIC_FROM"
	for c in "${from[@]}"; do
		c=$(echo "$c" | tr -d '[:space:]')
		[ -n "$c" ] && ufw allow from "$c" to any port "$PUBLIC_PORT" proto tcp comment "campusmobility users" >/dev/null
	done
fi
IFS=, read -ra ops <<<"$OPERATORS"
for c in "${ops[@]}"; do
	c=$(echo "$c" | tr -d '[:space:]')
	[ -n "$c" ] || continue
	ufw allow from "$c" to any port "$ADMIN_PORT" proto tcp comment "campusmobility operators" >/dev/null
	for p in $SSH_PORTS; do
		ufw allow from "$c" to any port "$p" proto tcp comment "campusmobility operators ssh" >/dev/null
	done
done
ufw --force enable >/dev/null
rm -f /etc/ufw/*.rules.[0-9]* /etc/ufw/*.rules.*_[0-9]* 2>/dev/null || true
note "열린 문: $PUBLIC_PORT (이용자: $PUBLIC_FROM), $ADMIN_PORT 와 SSH ${SSH_PORTS% } (운영자: $OPERATORS)"

# ---------------------------------------------------------------------------
say "https 확인"

# 도메인이면 이 서버(127.0.0.1)로 보낸다. IP 주소이면 그 주소로 보낸다: 브라우저처럼 인증서 이름(SNI)을 보내지 않으므로
curl_args=(-s -o /dev/null -w '%{http_code}' -m 10)
[ "$DOMAIN_IS_IP" = true ] || curl_args+=(--resolve "$DOMAIN:$PUBLIC_PORT:127.0.0.1")
ca=/var/lib/caddy/.local/share/caddy/pki/authorities/local/root.crt
host=$DOMAIN
ok=false
[ "$STANDBY" = false ] || { ok=skip; note "쉬는 서버라 확인하지 않습니다"; }
for _ in $(seq 1 30); do
	[ "$ok" = false ] || break
	extra=()
	[ "$TLS" = internal ] && [ -f "$ca" ] && extra=(--cacert "$ca")
	if [ "$(curl "${curl_args[@]}" "${extra[@]}" "https://$host/healthz" 2>/dev/null)" = 200 ]; then
		ok=true
		break
	fi
	sleep 2
done
if [ "$ok" = true ]; then
	note "https://$host/healthz 가 답합니다"
elif [ "$ok" = false ]; then
	note "아직 https 로 답하지 않습니다. 공인 인증서(acme)는 도메인이 이 서버를 가리키고 443이 열려 있어야 받습니다 (journalctl -u caddy)"
fi

# ---------------------------------------------------------------------------
say "끝"

note "이용자 화면: https://$host"
note "관리자 화면: https://$host:$ADMIN_PORT (운영자 주소에서만)"
note "관리자 추가: sudo campusmobility-admin add <ID> <이름>   (처음 로그인할 때 휴대폰 인증 앱을 등록)"
note "앱 기록:     journalctl -u campusmobility -f"
if [ "$MODE" = demo ]; then
	note "시연용 데모 계정의 비밀번호: sudo grep DEMO_PASSWORD $secrets"
	note "개발용 데모 관리자 admin 도 같은 비밀번호입니다. 쓰지 않으면 막으세요: sudo campusmobility-admin disable admin"
fi
note "비밀값 파일 $secrets 는 DB 백업과 다른 곳에 사본을 두세요. ADMIN_SECRET_KEY 를 잃으면 관리자 모두 인증 앱을 다시 등록합니다"
if [ -n "$BACKUP_S3_PREFIX" ]; then
	note "백업 상태:   sudo campusmobility-backup status"
	note "백업 키 파일 $ETC/backup.env 도 서버 밖에 사본을 두세요. 다른 서버에 복구할 때 두 파일이 모두 있어야 합니다"
fi
