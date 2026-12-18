import { useEffect, useRef, useState, type ReactNode, type RefObject } from "react";
import { BikeIcon } from "./CampusMap";
import { MENU, parseRoute, routeKey, type Route, type Screen } from "./route";

// 지금 주소의 화면. 메뉴는 보통 링크라 뒤로 가기와 새로 고침이 그대로 된다.
export function useRoute(): Route {
  const [route, setRoute] = useState(() => parseRoute(window.location.hash));
  useEffect(() => {
    const read = () => setRoute(parseRoute(window.location.hash));
    window.addEventListener("hashchange", read);
    return () => window.removeEventListener("hashchange", read);
  }, []);
  return route;
}

// 화면이 바뀌면 맨 위로 올리고 새 화면의 제목(h1)에 초점을 옮긴다: 화면 낭독기가 어디에 왔는지 읽는다.
// 처음 열 때는 옮기지 않는다. 숨긴 자전거 화면의 제목은 건너뛴다.
export function useFocusOnChange(route: Route, main: RefObject<HTMLElement | null>) {
  const key = routeKey(route);
  const shown = useRef(key);
  useEffect(() => {
    if (shown.current === key) return;
    shown.current = key;
    window.scrollTo(0, 0);
    main.current?.querySelector<HTMLElement>(".screen:not([hidden]) h1")?.focus({ preventScroll: true });
  }, [key, main]);
}

const icons: Record<Screen, ReactNode> = {
  home: <BikeIcon size={22} />,
  history: <LineIcon d="M6 3h12v18l-3-2-3 2-3-2-3 2zM9 8h6M9 12h6" />,
  credits: <LineIcon d="M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18M8 9.5l2 5.5 2-5.5 2 5.5 2-5.5M7.5 12h9" />,
  legal: <LineIcon d="M6 3h9l4 4v14H6zM15 3v4h4M9 12h6M9 16h6" />,
};

function LineIcon({ d }: { d: string }) {
  return (
    <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d={d} />
    </svg>
  );
}

// 화면 아래에 늘 떠 있는 메뉴. 엄지로 누르기 쉽게 56px 높이로 넷을 나란히 둔다.
export function Menu({ current }: { current: Screen }) {
  return (
    <nav className="menu" aria-label="메뉴">
      {MENU.map(({ screen, label, href }) => (
        <a key={screen} href={href} aria-current={screen === current ? "page" : undefined}>
          {icons[screen]}
          <span>{label}</span>
        </a>
      ))}
    </nav>
  );
}

// 한 화면의 틀: 제목(h1)으로 이름을 붙인 구역. 화면이 바뀌면 제목이 초점을 받는다.
export function ScreenBox({ id, title, children }: { id: string; title: string; children: ReactNode }) {
  return (
    <section className="screen" aria-labelledby={id}>
      <h1 id={id} className="screen-title" tabIndex={-1}>
        {title}
      </h1>
      {children}
    </section>
  );
}
