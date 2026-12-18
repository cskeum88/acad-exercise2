#!/usr/bin/env bash
# 설치한 서버를 운영자 PC에서 확인한다 (9-2단계의 시험). 연습 서버에 쓴다: 앱을 일부러 죽이고 멈추며,
# 시험용 관리자를 만들었다가 막는다. 이용자가 있는 서버에는 쓰지 않는다.
#
#   deploy/check.sh <ssh 이름> <서버 주소> [관리자 포트]
#   예: deploy/check.sh campus1 192.168.252.3
#   일부만: ONLY="8 9" deploy/check.sh campus1 192.168.252.3   (10은 백업. 다른 서버로 넘기는 시험은 restore-drill.sh)
#
# ssh 이름은 sudo 를 쓸 수 있는 계정으로 들어가는 이름이다 (SSH_CONFIG 로 설정 파일을 줄 수 있다).
# 이 PC는 서버 설정의 OPERATORS 안에 있어야 한다.

set -uo pipefail
HOST=${1:?ssh 이름}
ADDR=${2:?서버 주소}
ADMIN_PORT=${3:-8443}
SSH=(/usr/bin/ssh)
[ -n "${SSH_CONFIG:-}" ] && SSH+=(-F "$SSH_CONFIG")
on() { "${SSH[@]}" "$HOST" "$@"; }
PUB=https://$ADDR
ADM=https://$ADDR:$ADMIN_PORT
CURL=(curl -s -k -m 10)

# 고를 수 있다: ONLY="8 9" 이면 그 묶음만 본다 (기본은 모두)
want() { [ -z "${ONLY:-}" ] || [[ " $ONLY " == *" $1 "* ]]; }
mine=$(on 'echo ${SSH_CONNECTION%% *}')

pass=0
fail=0
ok() { pass=$((pass + 1)); printf '  통과  %s\n' "$*"; }
no() { fail=$((fail + 1)); printf '  실패  %s\n' "$*"; }
expect() { # expect 설명 기대값 실제값
	if [ "$2" = "$3" ]; then ok "$1"; else no "$1 (기대 $2, 실제 $3)"; fi
}
code() { "${CURL[@]}" -o /dev/null -w '%{http_code}' "$@"; }
psql_app() { on "sudo -u postgres psql -X -At -d campus -c \"$1\""; }
app_pid() { on 'systemctl show -p MainPID --value campusmobility'; }
# 앱이 https로 이용자를 받을 때까지 걸린 초(시작 시각부터, 답을 받은 때까지). 못 받으면 1을 돌려준다
# Caddy는 앱이 다시 켜지는 동안 요청을 10초까지 붙잡아 두므로, 한 번의 요청이 몇 초 걸릴 수 있다
seconds_until_healthy() { # seconds_until_healthy 시작시각 최대초 [달라야 할 PID]
	local start=$1 pid
	while [ $(($(date +%s) - start)) -le "$2" ]; do
		if [ "$(code "$PUB/healthz")" = 200 ]; then
			pid=$(app_pid)
			if [ -z "${3:-}" ] || { [ "$pid" != "$3" ] && [ "$pid" != 0 ]; }; then
				echo $(($(date +%s) - start))
				return 0
			fi
		fi
		sleep 1
	done
	return 1
}
last_remote_addr() { psql_app "SELECT remote_addr FROM audit_log WHERE action = '$1' ORDER BY id DESC LIMIT 1"; }

if want 0; then
printf '\n[0] 서버 시계\n'
skew=$(( $(on 'date +%s') - $(date +%s) ))
[ "${skew#-}" -le 2 ] && ok "서버 시계가 이 PC와 ${skew}초 차이" || no "서버 시계가 이 PC와 ${skew}초 다름 (인증 앱 로그인과 시간 규칙이 틀어짐)"
fi

if want 1; then
printf '\n[1] https와 문\n'
expect "이용자 상태 확인 https 200" 200 "$(code "$PUB/healthz")"
expect "상태 확인 본문" '{"ok":true}' "$("${CURL[@]}" "$PUB/healthz")"
expect "상태 확인은 저장하지 않게 보냄" 1 "$("${CURL[@]}" -D - -o /dev/null "$PUB/healthz" | grep -ci '^cache-control: no-store')"
expect "이용자 화면 200" 200 "$(code "$PUB/")"
expect "이용자 주소에는 관리자 화면이 없음" 404 "$(code "$PUB/admin/")"
expect "관리자 화면은 운영자 PC에서 200" 200 "$(code "$ADM/")"
expect "Server 머리글을 숨김" 0 "$("${CURL[@]}" -D - -o /dev/null "$PUB/healthz" | grep -ci '^server:')"
for p in 80 5432 8080 8081; do
	if nc -z -w 3 "$ADDR" "$p" 2>/dev/null; then no "포트 $p 가 바깥에 열려 있음"; else ok "포트 $p 는 바깥에서 닿지 않음"; fi
done
fi

if want 2; then
printf '\n[2] 프록시 뒤의 실제 주소\n'
"${CURL[@]}" -o /dev/null -H 'X-Forwarded-For: 10.8.0.7' -H 'Cookie: cm_session=not-a-session' "$PUB/api/v1/me"
expect "이용자 쪽 거절 기록에 이 PC의 주소 (꾸민 머리글 무시)" "$mine" "$(last_remote_addr session.rejected)"
on "sudo sed -i 's#^ADMIN_ALLOW_CIDRS=.*#ADMIN_ALLOW_CIDRS=10.8.0.0/24#' /etc/campusmobility/app.env && sudo systemctl restart campusmobility"
seconds_until_healthy "$(date +%s)" 60 >/dev/null
expect "허용 목록에 없는 운영자 PC는 403" 403 "$(code "$ADM/")"
expect "허용된 주소를 꾸며도 403" 403 "$(code -H 'X-Forwarded-For: 10.8.0.7' "$ADM/")"
expect "거절 기록에 이 PC의 주소" "$mine" "$(last_remote_addr admin.ip_rejected)"
on "sudo sed -i 's#^ADMIN_ALLOW_CIDRS=.*#ADMIN_ALLOW_CIDRS=$mine/32#' /etc/campusmobility/app.env && sudo systemctl restart campusmobility"
seconds_until_healthy "$(date +%s)" 60 >/dev/null
expect "되돌린 뒤 관리자 화면 200" 200 "$(code "$ADM/")"
fi

if want 3; then
printf '\n[3] 관리자 계정 명령과 인증 앱\n'
id=check$(date +%H%M%S)
pw=$(openssl rand -base64 18)
out=$(printf '%s\n' "$pw" | on "sudo campusmobility-admin add $id 시험관리자" 2>&1)
expect "서버 명령으로 관리자 추가" 0 "$?"
on "sudo campusmobility-admin list" | grep -q "^$id " && ok "목록에 보임" || no "목록에 없음: $out"
setup=$("${CURL[@]}" -H 'Content-Type: application/json' -d "{\"adminId\":\"$id\",\"password\":\"$pw\"}" "$ADM/admin/api/v1/login")
secret=$(printf '%s' "$setup" | python3 -I -c 'import json,sys; print(json.load(sys.stdin).get("secret",""))')
token=$(printf '%s' "$setup" | python3 -I -c 'import json,sys; print(json.load(sys.stdin).get("setupToken",""))')
[ -n "$secret" ] && ok "첫 로그인은 인증 앱 등록 안내" || no "등록 안내가 없음: $setup"
totp() {
	python3 -I - "$1" <<'PY'
import base64, hashlib, hmac, struct, sys, time
key = base64.b32decode(sys.argv[1] + "=" * (-len(sys.argv[1]) % 8))
h = hmac.new(key, struct.pack(">Q", int(time.time()) // 30), hashlib.sha1).digest()
o = h[-1] & 15
print("%06d" % ((struct.unpack(">I", h[o:o + 4])[0] & 0x7FFFFFFF) % 1000000))
PY
}
jar=$(mktemp)
st=$("${CURL[@]}" -o /dev/null -w '%{http_code}' -c "$jar" -H 'Content-Type: application/json' \
	-d "{\"setupToken\":\"$token\",\"otp\":\"$(totp "$secret")\"}" "$ADM/admin/api/v1/login/otp-setup")
expect "인증 앱 등록과 로그인" 200 "$st"
grep -q 'cm_admin' "$jar" && ok "관리자 세션 쿠키" || no "세션 쿠키가 없음"
expect "쿠키는 https 전용(Secure)" 1 "$(awk '$6=="cm_admin" && $4=="TRUE"' "$jar" | wc -l | tr -d ' ')"
expect "세션으로 내 정보 200" 200 "$(code -b "$jar" "$ADM/admin/api/v1/me")"
stored=$(psql_app "SELECT left(totp_secret, 3) FROM admins WHERE id = '$id'")
expect "인증 앱 비밀값은 암호화되어 저장" "v1:" "$stored"
on "sudo campusmobility-admin disable $id" >/dev/null
expect "막은 관리자의 세션은 끊김" 401 "$(code -b "$jar" "$ADM/admin/api/v1/me")"
expect "명령은 감사 기록에 남음" 2 "$(psql_app "SELECT count(*) FROM audit_log WHERE actor = 'server-cli' AND target = 'admin:$id'")"
rm -f "$jar"
fi

if want 4; then
printf '\n[4] 앱이 죽거나 멈추면 1분 안에 다시 켜짐\n'
pid=$(app_pid)
t0=$(date +%s)
on "sudo kill -KILL $pid"
s=$(seconds_until_healthy "$t0" 60 "$pid") && ok "죽인 앱이 ${s}초 만에 다시 이용자를 받음" || no "죽인 앱이 60초 안에 돌아오지 않음"
pid=$(app_pid)
t0=$(date +%s)
on "sudo kill -STOP $pid"
s=$(seconds_until_healthy "$t0" 60 "$pid") && ok "멈춘(응답 없는) 앱이 ${s}초 만에 새로 켜져 이용자를 받음" || no "멈춘 앱이 60초 안에 바뀌지 않음"
pid=$(app_pid)
# 주기 작업 하나를 붙잡는다: 자전거 목록 맞춤이 쓰는 표를 잠근다. 화면은 답하지만 작업이 멈춘다
on "sudo -u postgres psql -X -q -d campus -c 'BEGIN; LOCK TABLE bikes IN ACCESS EXCLUSIVE MODE; SELECT pg_sleep(75); COMMIT;'" >/dev/null 2>&1 &
locker=$!
start=$(date +%s)
changed=""
while [ $(($(date +%s) - start)) -le 70 ]; do
	now=$(app_pid)
	if [ "$now" != "$pid" ]; then changed=$(($(date +%s) - start)); break; fi
	sleep 1
done
[ -n "$changed" ] && ok "주기 작업이 멈춘 앱을 ${changed}초 만에 다시 켬 (계산한 최대 48초)" || no "주기 작업이 멈춰도 70초 안에 다시 켜지 않음"
wait "$locker" 2>/dev/null
s=$(seconds_until_healthy "$(date +%s)" 60) && ok "잠금이 풀리자 이용자를 받음" || no "잠금이 풀린 뒤에도 이용자를 받지 못함"
fi

if want 5; then
printf '\n[5] DB가 꺼지면 다시 켜지 않고 기다림\n'
pid=$(app_pid)
on "sudo systemctl stop postgresql@18-main"
sleep 45
expect "DB가 꺼진 동안 상태 확인은 503" 503 "$(code "$PUB/healthz")"
expect "DB가 꺼진 45초 동안 앱을 다시 켜지 않음" "$pid" "$(app_pid)"
t0=$(date +%s)
on "sudo systemctl start postgresql@18-main"
s=$(seconds_until_healthy "$t0" 60) && ok "DB가 돌아오자 ${s}초 만에 이용자를 받음" || no "DB가 돌아와도 이용자를 받지 못함"
expect "같은 앱이 계속 돎" "$pid" "$(app_pid)"
fi

if want 6; then
printf '\n[6] 서버를 다시 켜도 모두 돌아옴\n'
t0=$(date +%s)
on "sudo systemctl reboot" >/dev/null 2>&1
sleep 10
s=$(seconds_until_healthy "$t0" 180) && ok "다시 켠 서버가 ${s}초 뒤 이용자를 받음" || no "다시 켠 서버가 3분 안에 이용자를 받지 못함"
expect "방화벽이 켜져 있음" 1 "$(on 'sudo ufw status' | grep -c '^Status: active')"
fi

if want 7; then
printf '\n[7] 앱 격리 정도 (systemd-analyze security, 낮을수록 좋음)\n'
on 'systemd-analyze security campusmobility --no-pager 2>/dev/null | tail -1'
fi

if want 8; then
printf '\n[8] 설치 스크립트가 잘못된 설정을 거절함 (서버는 바뀌지 않음)\n'
before=$(on 'sudo sha256sum /etc/campusmobility/server.conf /etc/campusmobility/app.env /etc/campusmobility/secrets.env; sudo ufw status')
refuses() { # refuses 설명 설정
	local out
	out=$(printf '%s\n' "$2" | on 'f=$(mktemp); cat > "$f"; sudo /opt/campusmobility/current/install.sh "$f" 2>&1; echo "exit=$?"; rm -f "$f"')
	if printf '%s' "$out" | grep -q 'exit=1' && printf '%s' "$out" | grep -q '설치를 멈췄습니다'; then ok "$1"; else no "$1: $(printf '%s' "$out" | tail -2 | tr '\n' ' ')"; fi
}
base="DOMAIN=$ADDR
TLS=internal
MODE=demo
ADMIN_PORT=$ADMIN_PORT"
refuses "지금 SSH로 들어온 주소가 운영자 목록 밖이면 거절 (잠김 방지)" "$base
OPERATORS=10.8.0.0/24
PUBLIC_FROM=any"
refuses "시연용인데 들어올 사람의 주소가 없으면 거절" "$base
OPERATORS=$mine/32"
refuses "IP 주소에 공인 인증서를 받으려 하면 거절" "DOMAIN=$ADDR
TLS=acme
MODE=demo
OPERATORS=$mine/32
PUBLIC_FROM=any"
refuses "운영자 목록이 모든 주소이면 거절" "$base
OPERATORS=0.0.0.0/0
PUBLIC_FROM=any"
refuses "운영 모드는 10단계 전까지 거절" "DOMAIN=bike.example.ac.kr
TLS=acme
MODE=production
OPERATORS=$mine/32"
refuses "관리자 포트가 앱의 포트이면 거절" "$base
OPERATORS=$mine/32
PUBLIC_FROM=any
ADMIN_PORT=8081"
refuses "설정 파일의 명령은 실행하지 않고 거절" "$base
OPERATORS=$mine/32
PUBLIC_FROM=any
\$(touch /tmp/campus-check-pwned)"
refuses "백업 저장소 주소의 형식이 틀리면 거절" "$base
OPERATORS=$mine/32
PUBLIC_FROM=any
BACKUP_S3_PREFIX=https://campus-backup"
refuses "서버 이름에 대문자나 밑줄이 있으면 거절" "$base
OPERATORS=$mine/32
PUBLIC_FROM=any
SERVER_NAME=Campus_1"
out=$(on 'sudo /opt/campusmobility/current/install.sh --old-server-dead 2>&1; echo "exit=$?"')
printf '%s' "$out" | grep -q '설치를 멈췄습니다' && printf '%s' "$out" | grep -q 'exit=1' && ok "--old-server-dead 는 --restore 없이 거절" || no "--old-server-dead 를 받음: $(printf '%s' "$out" | tail -2 | tr '\n' ' ')"
if on 'test -x /usr/local/sbin/campusmobility-backup && [ ! -e /var/lib/campusmobility/standby ]'; then
	out=$(on 'sudo /opt/campusmobility/current/install.sh --restore 2>&1; echo "exit=$?"')
	printf '%s' "$out" | grep -q '지금 일하는 서버' && printf '%s' "$out" | grep -q 'exit=1' && ok "일하는 서버에서 백업 풀기(--restore)는 거절" || no "일하는 서버에서 --restore 를 받음: $(printf '%s' "$out" | tail -2 | tr '\n' ' ')"
	expect "거절한 뒤에도 일하는 서버 (쉬는 표시 없음, 앱 켜짐)" "0 active" "$(on 'echo "$(ls /var/lib/campusmobility/standby 2>/dev/null | wc -l | tr -d " ") $(systemctl is-active campusmobility)"')"
fi
expect "설정 파일의 명령이 실행되지 않음" 0 "$(on 'ls /tmp/campus-check-pwned 2>/dev/null | wc -l' | tr -d ' ')"
expect "거절한 뒤 설정·비밀값·방화벽이 그대로" "$before" "$(on 'sudo sha256sum /etc/campusmobility/server.conf /etc/campusmobility/app.env /etc/campusmobility/secrets.env; sudo ufw status')"
fi

if want 9; then
printf '\n[9] 켜지지 않는 새 버전은 이전 버전으로 되돌림 (약 2분, 그동안 서비스가 멈춤)\n'
prev=$(on 'readlink /opt/campusmobility/current')
out=$(on 'set -e; d=$(mktemp -d); cp -rL /opt/campusmobility/current/. "$d/"; printf "%s\n" "#!/bin/sh" "[ \"\$1\" = version ] && { echo broken-check; exit 0; }" "exit 1" > "$d/campusmobility"; sudo "$d/install.sh" 2>&1 | tail -1; rm -rf "$d"' 2>&1)
printf '%s' "$out" | grep -q '이전 버전' && ok "되돌렸다고 알림" || no "되돌림 알림이 없음: $out"
expect "이전 버전을 다시 가리킴" "$prev" "$(on 'readlink /opt/campusmobility/current')"
expect "켜지지 않은 버전은 남기지 않음" 0 "$(on 'ls -d /opt/campusmobility/releases/broken-check 2>/dev/null | wc -l' | tr -d ' ')"
s=$(seconds_until_healthy "$(date +%s)" 60) && ok "되돌린 앱이 이용자를 받음" || no "되돌린 앱이 이용자를 받지 못함"
fi

if want 10; then
printf '\n[10] 백업 (1분마다 서버 밖으로, 서버의 키로는 지울 수 없음)\n'
if ! on 'sudo test -r /etc/campusmobility/backup.conf'; then
	no "백업이 꺼져 있음 (server.conf 의 BACKUP_S3_PREFIX)"
else
	name=$(on "sudo sed -n 's/^SERVER_NAME=//p' /etc/campusmobility/backup.conf")
	expect "운영 서버 표시가 이 서버" "$name" "$(on 'sudo campusmobility-backup active')"
	expect "쉬는 표시가 없음" 0 "$(on 'ls /var/lib/campusmobility/standby 2>/dev/null | wc -l' | tr -d ' ')"
	expect "운영 서버 표시를 1분마다 확인 (타이머)" active "$(on 'systemctl is-active campusmobility-guard.timer')"
	expect "하루 한 번 기본 백업 (타이머)" active "$(on 'systemctl is-active campusmobility-basebackup.timer')"
	expect "앱은 쉬는 서버에서 켜지지 않게 되어 있음" 1 "$(on 'systemctl cat campusmobility' | grep -c '^ConditionPathExists=!/var/lib/campusmobility/standby')"
	on 'sudo campusmobility-backup has-base-backup' && ok "저장소에 기본 백업이 있음" || no "저장소에 기본 백업이 없음"
	expect "PostgreSQL 이 기록을 올리게 설정됨 (50초)" "on|50s" "$(psql_app "SELECT current_setting('archive_mode') || '|' || current_setting('archive_timeout')")"
	# 새 기록이 1분 안에 저장소에 올라가는가: 기록을 하나 남기고, 그 기록이 든 파일이 올라갈 때까지 잰다
	archived_within() { # archived_within 설명
		local start wal took=
		start=$(date +%s)
		wal=$(psql_app "SELECT pg_walfile_name(pg_current_wal_insert_lsn()) FROM (SELECT pg_logical_emit_message(false, 'check', 'backup')) m")
		while [ $(($(date +%s) - start)) -le 90 ]; do
			if [ "$(psql_app "SELECT coalesce(last_archived_wal = '$wal' OR left(last_archived_wal, 24) > '$wal', false) FROM pg_stat_archiver")" = t ]; then took=$(($(date +%s) - start)); break; fi
			sleep 2
		done
		[ -n "$took" ] && [ "$took" -le 60 ] && ok "$1: ${took}초 만에 저장소에 올라감 (1분 안)" || no "$1: 1분 안에 올라가지 않음 (${took:-90초 넘음})"
	}
	archived_within "새 기록"
	# PostgreSQL 18 은 다시 켠 뒤 첫 체크포인트까지 50초 닫기가 돌지 않아, 켜질 때 체크포인트를 하게 했다 (install.sh)
	on 'sudo systemctl restart postgresql@18-main'
	sleep 3
	archived_within "PostgreSQL 을 다시 켠 직후의 새 기록"
	seconds_until_healthy "$(date +%s)" 60 >/dev/null || no "PostgreSQL 을 다시 켠 뒤 앱이 이용자를 받지 못함"
	expect "마지막 올리기가 성공" t "$(psql_app "SELECT last_failed_time IS NULL OR last_failed_time < last_archived_time FROM pg_stat_archiver")"
	out=$(on 'f=$(mktemp); echo check > "$f"; sudo campusmobility-backup _walg st put --no-compress --no-encrypt "$f" checks/delete-test >/dev/null 2>&1; rm -f "$f"; sudo campusmobility-backup _walg st rm checks/delete-test 2>&1; echo "exit=$?"')
	printf '%s' "$out" | grep -q 'exit=0' && no "서버의 키로 저장소의 파일을 지울 수 있음" || ok "서버의 키로는 저장소의 파일을 지울 수 없음"
	expect "백업 키 파일은 root 와 postgres 만 읽음" "640 root postgres" "$(on 'stat -c "%a %U %G" /etc/campusmobility/backup.env')"
fi
fi

printf '\n결과: 통과 %d, 실패 %d\n' "$pass" "$fail"
[ "$fail" = 0 ]
