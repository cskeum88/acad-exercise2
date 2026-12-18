import { useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { BikeIcon } from "../CampusMap";
import { errorText, isOtp, otpDigits } from "./admin";
import { NETWORK_TEXT } from "./answer";
import type { Admin, AdminClient, OtpSetup } from "./api/client";
import { qrShape } from "./qr";

// 로그인과 처음 한 번의 인증 앱 등록.

// 로그인 화면 위에 보일 알림. error 면 경고(role=alert), 아니면 안내(role=status).
export type Note = { text: string; error: boolean };
export const note = (text: string, error = true): Note => ({ text, error });

function AuthHeader() {
  return (
    <div className="admin-auth-hero">
      <span className="brand-icon">
        <BikeIcon size={44} />
      </span>
      <h1>캠퍼스 자전거 관리자</h1>
    </div>
  );
}

type LoginProps = {
  client: AdminClient;
  notice?: Note;
  adminId?: string;
  onLoggedIn: (admin: Admin) => void;
  onEnroll: (setup: OtpSetup, adminId: string) => void;
};

export function Login({ client, notice, adminId: initialId, onLoggedIn, onEnroll }: LoginProps) {
  const [adminId, setAdminId] = useState(initialId ?? "");
  const [password, setPassword] = useState("");
  const [otp, setOtp] = useState("");
  const [message, setMessage] = useState<Note | undefined>(notice);
  const [busy, setBusy] = useState(false);
  // 개발 모드의 모의 인증 앱이면 6자리 칸을 감춘다. 모르면(조회 실패) 칸을 보여 준다.
  const [mockOtp, setMockOtp] = useState(false);

  useEffect(() => {
    let live = true;
    client
      .GET("/admin/api/v1/login/options", { params: {} })
      .then(({ data }) => {
        if (live) setMockOtp(data?.authenticator === "mock");
      })
      .catch(() => undefined);
    return () => {
      live = false;
    };
  }, [client]);

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (!mockOtp && otp !== "" && !isOtp(otp)) {
      setMessage(note("인증 앱 번호는 6자리 숫자예요. 처음 로그인이면 비워 두세요."));
      return;
    }
    setBusy(true);
    try {
      const { data, error, response } = await client.POST("/admin/api/v1/login", {
        body: { adminId: adminId.trim(), password, ...(otp && !mockOtp ? { otp } : {}) },
      });
      if (data && response.status === 202 && "setupToken" in data) onEnroll(data, adminId.trim());
      else if (data && "adminId" in data) onLoggedIn(data);
      else {
        setMessage(note(errorText(error?.code ?? "", error?.message)));
        setOtp(""); // 인증 앱 번호는 한 번만 쓸 수 있어 지운다
      }
    } catch {
      setMessage(note(NETWORK_TEXT));
    } finally {
      setBusy(false);
    }
  }

  return (
    <main className="admin-auth">
      <AuthHeader />
      <form className="admin-form" onSubmit={submit} aria-label="관리자 로그인">
        {message && (
          <p className={message.error ? "message" : "notice"} role={message.error ? "alert" : "status"}>
            {message.text}
          </p>
        )}
        <label className="field" htmlFor="admin-id">
          <span>관리자 ID</span>
          <input id="admin-id" name="adminId" autoComplete="username" required value={adminId} onChange={(e) => setAdminId(e.target.value)} />
        </label>
        <label className="field" htmlFor="admin-password">
          <span>비밀번호</span>
          <input
            id="admin-password"
            name="password"
            type="password"
            autoComplete="current-password"
            required
            value={password}
            onChange={(e) => setPassword(e.target.value)}
          />
        </label>
        {mockOtp ? (
          <p className="notice" data-testid="mock-otp">
            개발용 모의 인증이에요. 인증 앱 없이 관리자 ID와 비밀번호로 로그인합니다. 운영 서버에서는 인증 앱 6자리가 꼭 필요해요.
          </p>
        ) : (
          <>
            <label className="field" htmlFor="admin-otp">
              <span>인증 앱 6자리</span>
              <input
                id="admin-otp"
                name="otp"
                className="otp"
                inputMode="numeric"
                autoComplete="one-time-code"
                pattern="\d{6}"
                placeholder="000000"
                aria-describedby="admin-otp-hint"
                value={otp}
                onChange={(e) => setOtp(otpDigits(e.target.value))}
              />
            </label>
            <p id="admin-otp-hint" className="hint">
              처음 로그인할 때는 비워 두세요. 휴대폰 인증 앱을 등록하는 화면으로 이어집니다.
            </p>
          </>
        )}
        <button type="submit" disabled={busy}>
          로그인
        </button>
        <p className="hint center">허용된 운영자 PC나 VPN에서만 열려요. 30분 동안 쓰지 않으면 로그아웃됩니다.</p>
      </form>
    </main>
  );
}

type EnrollProps = {
  client: AdminClient;
  setup: OtpSetup;
  onDone: (admin: Admin) => void;
  onRestart: (notice?: Note) => void;
};

export function Enroll({ client, setup, onDone, onRestart }: EnrollProps) {
  const qr = useMemo(() => qrShape(setup.otpauthUri), [setup.otpauthUri]);
  const secretRef = useRef<HTMLTextAreaElement>(null);
  const [otp, setOtp] = useState("");
  const [message, setMessage] = useState("");
  const [copied, setCopied] = useState("");
  const [busy, setBusy] = useState(false);

  async function copy() {
    try {
      await navigator.clipboard.writeText(setup.secret);
      setCopied("키를 복사했어요.");
    } catch {
      // http 로 열면 클립보드를 쓸 수 없다. 글자를 골라 두고 직접 복사하게 한다.
      secretRef.current?.select();
      setCopied("키를 골라 두었어요. Ctrl+C(맥은 ⌘C)로 복사하세요.");
    }
  }

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (!isOtp(otp)) {
      setMessage("인증 앱에 나온 6자리 숫자를 넣어 주세요.");
      return;
    }
    setBusy(true);
    try {
      const { data, error } = await client.POST("/admin/api/v1/login/otp-setup", { body: { setupToken: setup.setupToken, otp } });
      if (data) onDone(data);
      // 등록 안내(setupToken)는 한 번만 쓸 수 있다. 실패하면 처음부터 다시 로그인한다.
      else if (error?.code === "OTP_SETUP_FAILED" || error?.code === "FORBIDDEN") onRestart(note(errorText(error.code)));
      else setMessage(errorText(error?.code ?? "", error?.message));
    } catch {
      setMessage(NETWORK_TEXT);
    } finally {
      setBusy(false);
    }
  }

  return (
    <main className="admin-auth wide">
      <AuthHeader />
      <form className="admin-form" onSubmit={submit} aria-label="인증 앱 등록">
        <h2>인증 앱 등록</h2>
        <p className="body">휴대폰 인증 앱(Google Authenticator 등)으로 QR을 찍고 앱에 나온 6자리를 넣으세요.</p>
        {message && (
          <p className="message" role="alert">
            {message}
          </p>
        )}
        <div className="enroll">
          <svg className="qr" viewBox={`0 0 ${qr.size} ${qr.size}`} role="img" aria-label="인증 앱 등록 QR 코드" shapeRendering="crispEdges">
            <rect width={qr.size} height={qr.size} fill="#FFFFFF" />
            <path d={qr.d} fill="#17211C" />
          </svg>
          <div className="stack">
            <p className="hint">QR을 찍을 수 없으면 앱에서 '설정 키 입력'을 고르고 이 키를 넣으세요.</p>
            <label className="field" htmlFor="otp-secret">
              <span>직접 넣는 키</span>
              <textarea
                id="otp-secret"
                ref={secretRef}
                className="secret"
                rows={2}
                readOnly
                spellCheck={false}
                value={setup.secret}
                onFocus={(e) => e.target.select()}
              />
            </label>
            <button type="button" className="secondary" onClick={copy}>
              키 복사
            </button>
            {copied && (
              <p className="hint" role="status">
                {copied}
              </p>
            )}
          </div>
        </div>
        <label className="field" htmlFor="enroll-otp">
          <span>인증 앱에 나온 6자리</span>
          <input
            id="enroll-otp"
            className="otp"
            inputMode="numeric"
            autoComplete="one-time-code"
            pattern="\d{6}"
            placeholder="000000"
            required
            value={otp}
            onChange={(e) => setOtp(otpDigits(e.target.value))}
          />
        </label>
        <button type="submit" disabled={busy}>
          등록하고 시작하기
        </button>
        <button type="button" className="secondary" onClick={() => onRestart()}>
          처음으로
        </button>
        <p className="hint center">이 안내는 10분 동안만 쓸 수 있어요. 지나면 다시 로그인하세요.</p>
      </form>
    </main>
  );
}
