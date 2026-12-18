import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ATTENTION_MS, REFRESH_MS, idleExpired } from "./admin";
import type { Admin, AdminClient } from "./api/client";
import { TABS, parseRoute, routeKey, tabBadge, tabHref, type Route } from "./route";
import { AlertsScreen } from "./screens/AlertsScreen";
import { AuditScreen } from "./screens/AuditScreen";
import { BikesScreen } from "./screens/BikesScreen";
import { FaultsScreen } from "./screens/FaultsScreen";
import { FeeRulesScreen } from "./screens/FeeRulesScreen";
import { PaymentsScreen } from "./screens/PaymentsScreen";
import { RentalsScreen } from "./screens/RentalsScreen";
import { askServer, usePoll, type Session } from "./session";
import type { Attention } from "./types";

type Props = {
  client: AdminClient;
  admin: Admin;
  onLogout: () => void;
  onExpired: () => void;
};

// 로그인한 뒤의 틀: 윗줄, 탭 메뉴와 처리할 일의 개수, 하나뿐인 알림 칸, 손대지 않으면 로그아웃.
export function Shell({ client, admin, onLogout, onExpired }: Props) {
  const route = useRoute();
  const [attention, setAttention] = useState<Attention | null>(null);
  const [notice, setNotice] = useState("");
  const idle = useIdleLogout(client, admin.idleTimeoutSeconds, onExpired);

  const ask = useCallback<Session["ask"]>(
    async (reply) => {
      const answer = await askServer(reply);
      if (answer.kind === "expired") onExpired();
      return answer;
    },
    [onExpired],
  );

  // 개수를 받지 못하면 마지막 개수를 그대로 둔다. 오류는 그 탭의 화면이 알린다.
  const count = useCallback(async () => {
    const answer = await ask(client.GET("/admin/api/v1/attention", { params: {} }));
    if (answer.kind === "ok") setAttention(answer.data);
  }, [ask, client]);

  const session = useMemo<Session>(() => ({ client, ask, say: setNotice, recount: () => void count(), idle }), [client, ask, count, idle]);

  useEffect(() => void count(), [count]);
  usePoll(session, count, ATTENTION_MS);

  const key = routeKey(route);
  useEffect(() => setNotice(""), [key]); // 다른 탭에서 한 일의 알림은 남기지 않는다
  const main = useFocusOnChange(key);

  return (
    <div className="admin">
      <div className="admin-top">
        <header className="topbar">
          <span className="brand">캠퍼스 자전거 관리자</span>
          <span className="who">
            <span>{admin.name}</span>
            <button type="button" className="link" onClick={onLogout}>
              로그아웃
            </button>
          </span>
        </header>
        <Tabs current={route.tab} attention={attention} />
      </div>
      <main className="admin-main" ref={main}>
        <div className="say" role="status">
          {notice && <p className="notice">{notice}</p>}
        </div>
        <CurrentScreen route={route} session={session} />
      </main>
    </div>
  );
}

function CurrentScreen({ route, session }: { route: Route; session: Session }) {
  switch (route.tab) {
    case "bikes":
      return <BikesScreen key={route.bikeId} session={session} bikeId={route.bikeId} />;
    case "faults":
      return <FaultsScreen session={session} />;
    case "rentals":
      return <RentalsScreen session={session} rentalId={route.rentalId} />;
    case "payments":
      return <PaymentsScreen session={session} />;
    case "alerts":
      return <AlertsScreen session={session} />;
    case "fees":
      return <FeeRulesScreen session={session} />;
    case "audit":
      return <AuditScreen session={session} />;
  }
}

function Tabs({ current, attention }: { current: Route["tab"]; attention: Attention | null }) {
  return (
    <nav className="tabs" aria-label="관리자 메뉴">
      {TABS.map(({ tab, label }) => {
        const badge = tabBadge(tab, attention);
        return (
          <a key={tab} href={tabHref(tab)} aria-current={tab === current ? "page" : undefined}>
            {label}
            {badge && (
              <>
                <span className="badge" aria-hidden="true">
                  {badge.text}
                </span>
                <span className="sr-only">{badge.label}</span>
              </>
            )}
          </a>
        );
      })}
    </nav>
  );
}

function useRoute(): Route {
  const [route, setRoute] = useState(() => parseRoute(window.location.hash));
  useEffect(() => {
    const read = () => setRoute(parseRoute(window.location.hash));
    window.addEventListener("hashchange", read);
    return () => window.removeEventListener("hashchange", read);
  }, []);
  return route;
}

// 화면이 바뀌면 맨 위로 올리고 새 화면의 제목(h1)에 초점을 옮긴다. 처음 열 때는 옮기지 않는다.
function useFocusOnChange(key: string) {
  const main = useRef<HTMLElement>(null);
  const shown = useRef(key);
  useEffect(() => {
    if (shown.current === key) return;
    shown.current = key;
    window.scrollTo(0, 0);
    main.current?.querySelector<HTMLElement>("h1")?.focus({ preventScroll: true });
  }, [key]);
  return main;
}

// 화면이 저절로 보내는 요청도 서버의 30분 타이머를 늘린다. 그래서 사람이 누르거나 입력한 때를 화면이 세고,
// 30분 동안 손대지 않았으면 스스로 로그아웃한다. 어느 탭을 보고 있든 같다.
function useIdleLogout(client: AdminClient, idleTimeoutSeconds: number, onExpired: () => void): () => boolean {
  const lastActivity = useRef(0); // 화면이 뜬 시각으로 아래 효과에서 채운다
  const leaving = useRef(false);

  useEffect(() => {
    const touch = () => (lastActivity.current = Date.now());
    touch();
    window.addEventListener("pointerdown", touch);
    window.addEventListener("keydown", touch);
    return () => {
      window.removeEventListener("pointerdown", touch);
      window.removeEventListener("keydown", touch);
    };
  }, []);

  const idle = useCallback(() => {
    if (leaving.current) return true;
    if (!idleExpired(lastActivity.current, Date.now(), idleTimeoutSeconds)) return false;
    leaving.current = true;
    void client
      .POST("/admin/api/v1/logout", { params: {} })
      .catch(() => undefined)
      .then(onExpired);
    return true;
  }, [client, idleTimeoutSeconds, onExpired]);

  useEffect(() => {
    const t = setInterval(idle, REFRESH_MS);
    return () => clearInterval(t);
  }, [idle]);
  return idle;
}
