import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { makeClient, type Client, type LegalDocumentKind, type Me } from "./api/client";
import { BikeIcon } from "./CampusMap";
import { CreditsScreen } from "./credits/CreditsScreen";
import { HistoryScreen } from "./history/HistoryScreen";
import { RentalDetail } from "./history/RentalDetail";
import { Home } from "./Home";
import { LegalScreen } from "./legal/LegalScreen";
import { Menu, useFocusOnChange, useRoute } from "./Nav";
import { won } from "./rental";
import { CREDITS_HREF, legalHref, type Route } from "./route";
import { useBikes } from "./useBikes";
import "./screens.css";

export function App() {
  const client = useMemo(() => makeClient(), []);
  const route = useRoute();
  const main = useRef<HTMLElement>(null);
  useFocusOnChange(route, main);
  const [me, setMe] = useState<Me | null | undefined>(undefined); // undefined: 확인 중

  // 적립금 잔액과 아직 동의하지 않은 문서도 여기서 온다. 예약·취소·만료·반납 뒤 다시 부른다.
  const loadMe = useCallback(
    async (first = false) => {
      const { data, response } = await client.GET("/api/v1/me");
      if (data) setMe(data);
      else if (first || response.status === 401) setMe(null);
    },
    [client],
  );

  useEffect(() => {
    void loadMe(true);
  }, [loadMe]);

  const refreshMe = useCallback(() => void loadMe(), [loadMe]);

  const logout = useCallback(async () => {
    await client.POST("/auth/logout", { params: {} });
    setMe(null);
  }, [client]);

  const agreed = useCallback((stillNeeded: LegalDocumentKind[]) => setMe((m) => m && { ...m, consentsNeeded: stillNeeded }), []);

  if (me === undefined) return <main className="app" aria-busy="true" />;
  if (me === null && route.screen === "legal") {
    return (
      <main ref={main} className="app">
        <LegalScreen client={client} kind={route.kind} signedIn={false} />
      </main>
    );
  }
  if (me === null) return <Login />;
  return (
    <div className="app with-menu">
      <TopBar me={me} onLogout={logout} />
      <main ref={main}>
        <Screens me={me} client={client} route={route} onLogout={logout} onMeChange={refreshMe} onAgreed={agreed} />
      </main>
      <Menu current={route.screen} />
    </div>
  );
}

function Login() {
  const failed = new URLSearchParams(window.location.search).get("login") === "failed";
  return (
    <main className="app login">
      <div className="login-hero">
        <span className="brand-icon">
          <BikeIcon size={56} />
        </span>
        <h1>캠퍼스 자전거</h1>
        <p>지도에서 자전거를 찾고, 기본 요금을 먼저 내고, QR로 잠금을 풀어 타세요.</p>
      </div>
      <div className="login-actions">
        {failed && (
          <p className="message" role="alert">
            로그인하지 못했어요. 다시 시도해 주세요.
          </p>
        )}
        <a className="button" href="/auth/login">
          학교 계정으로 로그인
        </a>
        <p className="hint center">로그인하면 학교에서 학번·교번과 이름을 받아요. 비밀번호는 학교에서만 확인하고 저희는 받지 않아요.</p>
        <a className="text-link" href={legalHref()}>
          약관과 개인정보 처리방침 보기
        </a>
      </div>
    </main>
  );
}

function TopBar({ me, onLogout }: { me: Me; onLogout: () => void }) {
  return (
    <header className="topbar">
      <span className="brand">캠퍼스 자전거</span>
      <span className="who">
        <a className="credit" href={CREDITS_HREF}>{`적립금 ${won(me.creditBalanceKrw)}`}</a>
        <span>{me.name}</span>
        <button type="button" className="link" onClick={onLogout}>
          로그아웃
        </button>
      </span>
    </header>
  );
}

type ScreensProps = {
  me: Me;
  client: Client;
  route: Route;
  onLogout: () => void;
  onMeChange: () => void;
  onAgreed: (stillNeeded: LegalDocumentKind[]) => void;
};

// 메뉴가 고르는 화면들. 자전거 화면은 늘 떠 있고(타는 동안 다른 화면을 봐도 이어진다), 나머지는 열 때마다 새로 그린다.
function Screens({ me, client, route, onLogout, onMeChange, onAgreed }: ScreensProps) {
  const list = useBikes(client);
  const active = route.screen === "home";
  return (
    <>
      <Home me={me} client={client} list={list} active={active} onLogout={onLogout} onMeChange={onMeChange} onAgreed={onAgreed} />
      {route.screen === "history" &&
        (route.rentalId ? (
          <RentalDetail key={route.rentalId} client={client} id={route.rentalId} nameOf={list.nameOf} />
        ) : (
          <HistoryScreen client={client} nameOf={list.nameOf} />
        ))}
      {route.screen === "credits" && <CreditsScreen client={client} nameOf={list.nameOf} onOpen={onMeChange} />}
      {route.screen === "legal" && <LegalScreen client={client} kind={route.kind} signedIn />}
    </>
  );
}
