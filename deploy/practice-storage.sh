#!/usr/bin/env bash
# 연습용 백업 저장소 (9-3단계). 실제 서버의 백업은 AWS S3(서울)에 둔다(9-4). 이 스크립트는 연습 서버
# 옆의 빈 Ubuntu 26.04 가상 머신 하나를 S3처럼 동작하는 저장소로 만든다. 운영에는 쓰지 않는다.
#
#   sudo ./practice-storage.sh <서버들이 있는 주소 범위>     예: sudo ./practice-storage.sh 192.168.252.0/24
#
# 쓰는 것: Versity S3 Gateway (Apache-2.0, 파일을 S3로 보여 준다). 판 버전을 남겨(versioning) 덮어써도
# 지난 판이 남는다. 서버용 계정은 읽고 올릴 수만 있고 지우지 못한다 (AWS에서 할 일과 같은 규칙).
# 끝나면 서버용 계정의 키를 보여 준다: 각 서버의 /etc/campusmobility/backup.env 에 적는다.

set -Eeuo pipefail
umask 022

VERSION=1.12.0
DEB_URL=https://github.com/versity/versitygw/releases/download/v$VERSION/versitygw_${VERSION}_linux_amd64.deb
DEB_SHA256=de6ed467d5e2014d517be50025cfe5510501b3d13002bffb39b6eaf7f608388e
PORT=7070
BUCKET=campus-backup
SERVER_ACCOUNT=campus-server
REGION=us-east-1
DIR=/srv/versitygw
ENV=/etc/versitygw/practice.env

die() { printf '\n멈췄습니다: %s\n' "$*" >&2; exit 1; }
note() { printf '   %s\n' "$*"; }
trap 'die "${BASH_COMMAND} 줄에서 실패했습니다 (줄 ${LINENO})"' ERR

[ "$(id -u)" = 0 ] || die "sudo 로 실행하세요"
FROM=${1:?서버들이 있는 주소 범위 (예: 192.168.252.0/24)}
python3 -I -c 'import ipaddress,sys; ipaddress.ip_network(sys.argv[1], strict=False)' "$FROM" 2>/dev/null || die "주소 범위가 아닙니다: $FROM"

export DEBIAN_FRONTEND=noninteractive NEEDRESTART_SUSPEND=1
apt-get -qq update >/dev/null
apt-get -qq install -y curl ufw openssl >/dev/null
if ! dpkg -s versitygw 2>/dev/null | grep -q "^Version: $VERSION"; then
	tmp=$(mktemp -d)
	curl -fsSL --proto '=https' -o "$tmp/vgw.deb" "$DEB_URL"
	echo "$DEB_SHA256  $tmp/vgw.deb" | sha256sum -c --quiet - || die "내려받은 꾸러미의 확인값이 다릅니다"
	apt-get -qq install -y "$tmp/vgw.deb" >/dev/null
	rm -rf "$tmp"
fi
note "$({ versitygw --version 2>&1 || true; } | sed -n "/Version/p")"

install -d -m 0700 "$DIR" "$DIR/data" "$DIR/versions" "$DIR/iam" /etc/versitygw
if [ ! -s "$ENV" ]; then
	{
		echo "ROOT_ACCESS_KEY=practice-root"
		echo "ROOT_SECRET_KEY=$(openssl rand -hex 24)"
		echo "SERVER_SECRET_KEY=$(openssl rand -hex 24)"
	} >"$ENV"
	chmod 0600 "$ENV"
fi
# shellcheck source=/dev/null
. "$ENV"

cat >/etc/systemd/system/practice-s3.service <<EOF
[Unit]
Description=연습용 백업 저장소 (S3처럼 동작)
After=network-online.target
Wants=network-online.target

[Service]
EnvironmentFile=$ENV
ExecStart=/usr/bin/versitygw --port :$PORT --region $REGION --iam-dir $DIR/iam posix --versioning-dir $DIR/versions $DIR/data
Restart=always
RestartSec=2s

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable --quiet practice-s3
systemctl restart practice-s3
for _ in $(seq 1 20); do
	curl -s -o /dev/null "http://127.0.0.1:$PORT/" && break
	sleep 1
done

s3() { # s3 계정 비밀키 방법 경로 [curl 인자...]
	local who=$1 secret=$2 method=$3 path=$4
	shift 4
	curl -s -o /tmp/s3.out -w '%{http_code}' --aws-sigv4 "aws:amz:$REGION:s3" --user "$who:$secret" -X "$method" "$@" "http://127.0.0.1:$PORT$path"
}
admin() { versitygw admin --access "$ROOT_ACCESS_KEY" --secret "$ROOT_SECRET_KEY" --endpoint-url "http://127.0.0.1:$PORT" "$@"; }

if ! admin list-users 2>/dev/null | grep -q "$SERVER_ACCOUNT"; then
	admin create-user --access "$SERVER_ACCOUNT" --secret "$SERVER_SECRET_KEY" --role user >/dev/null
fi
code=$(s3 "$ROOT_ACCESS_KEY" "$ROOT_SECRET_KEY" PUT "/$BUCKET")
case "$code" in 200 | 409) ;; *) cat /tmp/s3.out >&2; die "저장 공간을 만들지 못했습니다 ($code)" ;; esac
code=$(s3 "$ROOT_ACCESS_KEY" "$ROOT_SECRET_KEY" PUT "/$BUCKET?versioning" -H 'Content-Type: application/xml' \
	--data '<VersioningConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Status>Enabled</Status></VersioningConfiguration>')
[ "$code" = 200 ] || { cat /tmp/s3.out >&2; die "지난 판 남기기를 켜지 못했습니다 ($code)"; }
policy=$(
	cat <<EOF
{
  "Version": "2012-10-17",
  "Statement": [
    {"Sid": "ServersReadAndAdd", "Effect": "Allow", "Principal": "$SERVER_ACCOUNT",
     "Action": ["s3:ListBucket", "s3:GetObject", "s3:PutObject", "s3:ListMultipartUploadParts", "s3:AbortMultipartUpload", "s3:ListBucketMultipartUploads"],
     "Resource": ["arn:aws:s3:::$BUCKET", "arn:aws:s3:::$BUCKET/*"]},
    {"Sid": "ServersNeverDelete", "Effect": "Deny", "Principal": "$SERVER_ACCOUNT",
     "Action": ["s3:DeleteObject", "s3:DeleteObjectVersion", "s3:PutBucketPolicy", "s3:DeleteBucketPolicy", "s3:PutBucketVersioning", "s3:PutLifecycleConfiguration", "s3:DeleteBucket"],
     "Resource": ["arn:aws:s3:::$BUCKET", "arn:aws:s3:::$BUCKET/*"]}
  ]
}
EOF
)
code=$(s3 "$ROOT_ACCESS_KEY" "$ROOT_SECRET_KEY" PUT "/$BUCKET?policy" -H 'Content-Type: application/json' --data "$policy")
case "$code" in 200 | 204) ;; *) cat /tmp/s3.out >&2; die "서버용 규칙을 적지 못했습니다 ($code)" ;; esac

# 확인: 서버용 계정은 올리고 읽을 수 있지만 지우지 못한다
key=/practice-check/$(date +%s)
[ "$(s3 "$SERVER_ACCOUNT" "$SERVER_SECRET_KEY" PUT "/$BUCKET$key" --data 'check')" = 200 ] || die "서버용 계정이 올리지 못합니다"
[ "$(s3 "$SERVER_ACCOUNT" "$SERVER_SECRET_KEY" GET "/$BUCKET$key")" = 200 ] || die "서버용 계정이 읽지 못합니다"
code=$(s3 "$SERVER_ACCOUNT" "$SERVER_SECRET_KEY" DELETE "/$BUCKET$key")
[ "$code" = 403 ] || die "서버용 계정이 지울 수 있습니다 ($code). 규칙을 확인하세요"
s3 "$ROOT_ACCESS_KEY" "$ROOT_SECRET_KEY" DELETE "/$BUCKET$key" >/dev/null
note "서버용 계정: 올리기·읽기 됨, 지우기 거절(403)"

ufw --force reset >/dev/null
ufw default deny incoming >/dev/null
ufw default allow outgoing >/dev/null
ufw allow from "$FROM" to any port "$PORT" proto tcp comment "practice backup storage" >/dev/null
ufw allow from "$FROM" to any port 22 proto tcp comment "practice ssh" >/dev/null
ufw --force enable >/dev/null

ip=$(ip -4 -o route get 1.1.1.1 | awk '{ for (i = 1; i <= NF; i++) if ($i == "src") print $(i + 1) }')
cat <<EOF

연습용 백업 저장소가 준비되었습니다.

서버 설정 (server.conf):
  BACKUP_S3_PREFIX=s3://$BUCKET/campusmobility
  BACKUP_S3_ENDPOINT=http://$ip:$PORT
  BACKUP_S3_REGION=$REGION

각 서버의 /etc/campusmobility/backup.env (root:postgres, 0640) 에 적을 키:
  BACKUP_ACCESS_KEY_ID=$SERVER_ACCOUNT
  BACKUP_SECRET_ACCESS_KEY=(sudo grep SERVER_SECRET_KEY $ENV 로 보기)
EOF
