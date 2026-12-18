# 서버 설치와 운영 안내

캠퍼스 이동수단 앱을 Ubuntu 26.04 서버 한 대에 설치하고 운영하는 방법이다 (docs/implementation-plan.md 9단계).
서버 한 대에 앱, PostgreSQL 18, Caddy(https), 서버 방화벽, 백업(WAL-G)이 함께 돈다. Docker는 쓰지 않는다.
백업은 서버 밖 저장소(운영은 AWS S3 서울)에 1분마다 암호화해 올리고, 서버가 고장 나면 다른 서버에 2시간 안에 푼다(8장).

## 1. 묶음 만들기 (개발 PC)

```
make release                      # 인텔·AMD 서버
make release RELEASE_ARCH=arm64   # ARM 서버
```

`release/campusmobility-버전-linux-amd64.tar.gz` 가 생긴다. 실행 파일 하나에 화면이 들어 있다.

## 2. 처음 설치 (서버)

```
tar xzf campusmobility-버전-linux-amd64.tar.gz
cd campusmobility-버전
cp server.conf.example server.conf
nano server.conf                  # DOMAIN, TLS, MODE, OPERATORS, PUBLIC_FROM, SERVER_NAME, BACKUP_S3_*
sudo install -d /etc/campusmobility
sudo install -m 0600 backup.env /etc/campusmobility/   # 백업 저장소의 서버용 키 두 줄 (8장)
sudo ./install.sh server.conf
```

설치가 하는 일

| 순서 | 하는 일 |
|---|---|
| 확인 | Ubuntu 26.04인지, 설정이 맞는지, SSH로 들어온 주소가 OPERATORS 안에 있는지(방화벽을 켠 뒤에도 다시 들어올 수 있게) |
| 꾸러미 | PostgreSQL 18, Caddy(공식 저장소), ufw |
| DB | `campusmobility` 계정과 `campus` DB. 앱은 서버 안에서만 비밀번호 없이 접속한다 |
| 백업 | WAL-G(버전과 확인값 고정)를 두고, 백업 암호화 키를 처음 한 번 만들고, 운영 서버 표시를 이 서버로 적고, 첫 기본 백업을 올린다 (8장) |
| 비밀값 | `/etc/campusmobility/secrets.env` 를 처음 한 번 만든다. 인증 앱 암호화 키, 통보 서명 키, 시연용 데모 비밀번호 |
| 앱 | `/opt/campusmobility/releases/버전/` 에 두고 `current` 가 가리킨다. systemd가 켜고, 멈추면 1분 안에 다시 켠다 |
| https | Caddy가 443(이용자)과 ADMIN_PORT(관리자)를 받아 앱에 넘긴다 |
| 방화벽 | 443은 PUBLIC_FROM 에서, 관리자 포트와 SSH(22)는 OPERATORS 에서만 들어온다. 나머지는 모두 막는다 |

## 3. 관리자 만들기

```
sudo campusmobility-admin add kim 김운영     # 비밀번호를 두 번 묻는다
sudo campusmobility-admin list
```

처음 로그인할 때 휴대폰 인증 앱을 등록한다. 막기, 다시 쓰게 하기, 비밀번호와 인증 앱 초기화는
`sudo campusmobility-admin` 을 인자 없이 실행하면 나오는 안내를 본다. 모든 변경은 감사 기록에 남는다.

## 4. 새 버전으로 바꾸기

새 묶음을 풀고 그 안에서 `sudo ./install.sh` 를 실행한다. 새 앱이 90초 안에 상태 확인을 통과하지 못하면
이전 버전으로 되돌린다. 최근 세 버전을 남긴다.

> DB 구조 변경은 되돌리지 않는다. 이전 버전으로 돌아가도 새 버전이 더한 표와 칸은 남는다.

## 5. 설정 바꾸기

`/etc/campusmobility/server.conf` 를 고친 뒤 `sudo /opt/campusmobility/current/install.sh` 를 실행한다.
방화벽 규칙, Caddy 설정, `app.env` 는 설치가 다시 만든다. 손으로 고친 내용은 사라진다.

요금 규칙은 `/etc/campusmobility/fee-rules.json` 을 고치면 2초 안에 새 예약부터 적용된다.
검사를 통과하지 못한 파일은 적용되지 않고 관리자 화면의 요금 규칙 탭에 오류가 보인다.

## 6. 살펴보기

| 보고 싶은 것 | 명령 |
|---|---|
| 앱이 도는지 | `systemctl status campusmobility` |
| 앱 기록 | `journalctl -u campusmobility -f` |
| 이용자를 받을 수 있는지 | `curl -s http://127.0.0.1:8080/healthz` (200이면 됨) |
| https | `journalctl -u caddy -f` |
| 방화벽 | `sudo ufw status verbose` |
| 백업 | `sudo campusmobility-backup status` (운영 서버 표시, 마지막으로 올린 기록, 기본 백업 목록) |

## 7. 설치한 서버 확인하기 (연습 서버에서만)

```
deploy/check.sh <ssh 이름> <서버 주소>        # 예: deploy/check.sh campus1 192.168.252.3
```

운영자 PC에서 실행한다. https와 닫힌 포트, 프록시 뒤의 실제 주소와 관리자 허용 목록, 관리자 명령과 인증 앱 로그인,
앱을 죽이거나 멈췄을 때 1분 안에 다시 켜지는지, DB가 꺼졌을 때 기다리는지, 서버를 다시 켰을 때 모두 돌아오는지,
잘못된 설정을 거절하는지, 켜지지 않는 버전을 이전 버전으로 되돌리는지, 백업이 1분 안에 올라가고 서버의 키로는
지울 수 없는지(10) 본다. 일부만 보려면 `ONLY="8 9" deploy/check.sh ...`.
앱을 일부러 죽이고 서버를 다시 켜므로 이용자가 있는 서버에는 쓰지 않는다.

서버 고장과 복구 시험은 `deploy/restore-drill.sh` 로 한다 (8.6).

## 8. 백업과 다른 서버로 옮기기

### 8.1 백업이 하는 일

| 무엇 | 어떻게 |
|---|---|
| DB 전체 (기본 백업) | 하루 한 번 새벽 4시 30분 무렵. 설치할 때와 복구한 뒤에도 한 번 |
| 그 사이 바뀐 기록 | PostgreSQL 이 50초마다(바뀐 것이 있을 때) 기록 파일을 닫고 바로 올린다. 서버가 갑자기 꺼져도 잃는 기록은 1분을 넘지 않는다. PostgreSQL 이 켜질 때마다 체크포인트를 한 번 한다(다시 켠 직후에도 50초 닫기가 돌게) |
| 암호화 | 서버에서 암호화한 뒤 올린다. 키는 `/etc/campusmobility/backup.env` 의 `BACKUP_SECRET_KEY`. 저장소에서는 내용을 볼 수 없다 |
| 지우기 | 서버의 저장소 키는 읽기와 올리기만 된다. 서버가 뚫려도 백업을 지우거나 덮지 못한다(저장소가 옛 판을 남긴다). 오래된 백업은 저장소의 보관 규칙이 지운다 |
| 운영 서버 표시 | 저장소의 `active-server` 에 지금 일할 서버의 이름을 적는다. 서버는 켜질 때와 1분마다 확인하고, 다른 서버의 이름이 적혀 있으면 앱을 끄고 마지막 기록을 올린 뒤 쉰다. 쉬는 서버는 다시 켜도 앱을 켜지 않고 기록도 올리지 않는다 |

### 8.2 처음 준비

1. 저장소에 이 서비스의 저장공간과 서버용 키를 만든다. 서버용 키는 읽기와 올리기만 되고 지우기는 안 되게 한다.
   운영(AWS S3 서울)은 9-4단계에서 만든다. 연습 서버는 `deploy/practice-storage.sh` 로 저장소 서버를 만든다 (8.7).
2. `server.conf` 에 `SERVER_NAME`(서버마다 다른 이름), `BACKUP_S3_PREFIX`, `BACKUP_S3_ENDPOINT`(AWS이면 비움), `BACKUP_S3_REGION` 을 적는다.
3. 서버용 키 두 줄을 `/etc/campusmobility/backup.env` 에 둔다 (`BACKUP_ACCESS_KEY_ID=...`, `BACKUP_SECRET_ACCESS_KEY=...`).
   `sudo ./install.sh` 가 암호화 키를 더하고 첫 기본 백업을 올린다.
4. `secrets.env` 와 `backup.env` 의 사본을 서버 밖(운영자의 비밀번호 관리 도구 등)에 둔다. **두 파일이 없으면 다른 서버에 복구할 수 없다.**
   `backup.env` 를 잃으면 백업을 풀 수 없고, `secrets.env` 를 잃으면 복구한 서버에서 관리자 인증 앱과 통보 서명이 맞지 않는다.

### 8.3 서버가 고장 났을 때 (다른 서버에 복구)

목표는 2시간 안이다. 연습 서버에서는 빈 서버에 설치부터 해서 고장 85초 뒤에 이용자를 받았고, 잃은 기록은 35초였다
(docs/implementation-plan.md 9-3 결과). 2시간의 대부분은 고장을 알고 판단하는 시간이다.

1. 옛 서버가 정말 꺼졌는지 확인한다. 살아서 이용자를 받는데 저장소에 닿지 못하면 스스로 쉬지 못한다. 그때 새 서버를
   열면 두 서버가 함께 예약을 받는다. 확실하지 않으면 옛 서버의 전원이나 네트워크를 끊는다.
2. 새 서버(Ubuntu 26.04)에 묶음과 `server.conf`(새 `SERVER_NAME`, 같은 `DOMAIN`), 사본 두 개를 두고 푼다.

   ```
   sudo install -d /etc/campusmobility
   sudo install -m 0600 secrets.env backup.env /etc/campusmobility/
   sudo ./install.sh server.conf --restore --old-server-dead
   ```

   운영 서버 표시를 새 서버로 바꾸고, 최신 기본 백업과 그 뒤의 기록을 모두 풀고, 앱을 켠다. 새 서버도 바로 1분마다 백업한다.
3. 도메인이 새 서버를 가리키게 바꾼다. 공인 인증서(acme)는 그 뒤에 받는다.
4. 관리자 화면의 결제 불일치를 본다. 결제 대조가 3분마다 PG 거래와 원장을 맞춰 보므로, 잃은 마지막 1분 안의 결제가 여기에 나온다.
   그 1분 안에 예약하거나 반납한 이용자는 다시 확인한다.
5. 옛 서버를 고쳐 다시 켜면 운영 서버 표시를 보고 스스로 쉬는 서버가 된다. 옛 서버의 DB는 그대로 남아 있다.

### 8.4 계획해서 옮길 때 (두 서버 모두 살아 있음)

넘겨받을 서버에서 실행한다. 이미 설치한 서버이면 `sudo /opt/campusmobility/current/install.sh --restore`, 빈 서버이면 8.3의 2처럼 하되 `--old-server-dead` 를 빼고 실행한다.

옛 서버가 1분 안에 앱을 끄고 마지막 기록을 올렸다는 답을 저장소에 남길 때까지 기다린 뒤(최대 150초) 푼다. 잃는 기록이 없다.
답이 없으면 아무것도 풀지 않고 멈춘다. 이때는 어느 서버도 이용자를 받지 않을 수 있으니, 옛 서버를 끈 것을 확인하고 `--old-server-dead` 를 붙여 다시 실행한다.

### 8.5 복구한 뒤

- 복구한 서버의 이전 DB는 `/var/lib/postgresql/18/main.before-restore-시각` 에 남는다. 확인한 뒤 지운다.
- 일하는 서버에서 `--restore` 를 실행하면 멈춘다(최신 기록을 덮지 않게).

### 8.6 복구 시험 (연습 서버에서만)

```
DRILL_DIR=~/drill deploy/restore-drill.sh crash <A ssh> <A 주소> <B ssh> <B 주소> <B의 server.conf> <묶음.tar.gz>
DRILL_DIR=~/drill deploy/restore-drill.sh returned <A ssh> <A 주소>       # A의 전원을 다시 켠 뒤
DRILL_DIR=~/drill deploy/restore-drill.sh handover <B ssh> <B 주소> <A ssh> <A 주소>
DRILL_DIR=~/drill deploy/restore-drill.sh cleanup <일하는 서버 ssh>
```

`crash` 는 일하는 서버 A에 시험 관리자와 1초마다 쌓이는 시험 기록을 만들고, A의 전원을 갑자기 끈 뒤 B에 백업을 푼다.
고장에서 B가 이용자를 받기까지 걸린 시간, 잃은 기록(초), A에서 등록한 관리자가 B에서 인증 앱으로 로그인하는지, B도 백업하는지 본다.
`returned` 는 다시 켜진 A가 스스로 쉬는지, `handover` 는 두 서버가 살아 있을 때 넘기면 잃는 기록이 없는지 본다.
`DRILL_DIR` 에는 비밀값 사본과 시험 관리자의 비밀번호가 생긴다. 끝나면 `cleanup` 으로 시험 관리자를 막고 시험 DB와 이 사본을 지운다.

### 8.7 연습용 저장소

연습 서버는 AWS 대신 같은 PC의 다른 연습 서버를 저장소로 쓴다. 그 서버에서 `sudo ./practice-storage.sh 192.168.252.0/24`
(들어올 수 있는 주소 범위)를 실행하면 S3 와 같은 방식으로 받는 저장소(Versity S3 Gateway, 버전 고정)를 켜고, 저장공간 `campus-backup`,
지우기가 막힌 서버용 키, 옛 판 남기기를 만든 뒤 server.conf 에 적을 값을 알려 준다. 비용은 들지 않는다.
연습용이라 https 없이 같은 PC 안의 사설 네트워크로만 주고받는다(내용은 서버에서 암호화한 뒤 보낸다).

## 9. 꼭 지킬 것

- `/etc/campusmobility/secrets.env` 와 `backup.env` 의 사본을 서버와 DB 백업 밖에 둔다. `ADMIN_SECRET_KEY` 를 잃으면 관리자 모두 인증 앱을 다시 등록해야 하고, `BACKUP_SECRET_KEY` 를 잃으면 백업을 풀 수 없다.
- 운영 서버 표시를 손으로 바꾸지 않는다. 서버를 옮길 때는 넘겨받을 서버에서 `install.sh --restore` 를 쓴다.
- 시연용(MODE=demo)은 모의 연동으로 돈다. 실제 결제나 잠금 해제가 없으니 정해진 사람만 들어오게 PUBLIC_FROM 을 적는다.
- 운영(MODE=production)은 실제 연동(10단계)을 마치기 전에는 켜지지 않는다.
