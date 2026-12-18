// "더 보기"로 이어 받는 목록의 상태 (이용 내역, 적립금 내역). 서버는 다음 쪽이 있을 때만 next 를 준다.
export type Page<T, C> = { items: T[]; next?: C };

export type Paged<T, C> = {
  status: "loading" | "failed" | "ready"; // 첫 쪽
  items: T[];
  next?: C;
  more: "idle" | "loading" | "failed"; // 다음 쪽
};

export type PagedAction<T, C> =
  | { type: "open" } // 처음부터 다시 받기 시작
  | { type: "opened"; page: Page<T, C> | null } // 첫 쪽의 답 (null: 받지 못함)
  | { type: "more" } // 다음 쪽을 받기 시작
  | { type: "added"; page: Page<T, C> | null; after: C }; // 다음 쪽의 답. after: 그 쪽을 부를 때 보낸 값

export const emptyList: Paged<never, never> = { status: "loading", items: [], more: "idle" };

export function pagedReducer<T, C>(list: Paged<T, C>, action: PagedAction<T, C>): Paged<T, C> {
  switch (action.type) {
    case "open":
      return emptyList;
    case "opened":
      if (!action.page) return { status: "failed", items: [], more: "idle" };
      return { status: "ready", items: action.page.items, next: action.page.next, more: "idle" };
    case "more":
      return { ...list, more: "loading" };
    case "added":
      if (action.after !== list.next) return list; // 그 사이 목록을 새로 열었으면 앞선 답은 버린다
      if (!action.page) return { ...list, more: "failed" };
      return { ...list, items: [...list.items, ...action.page.items], next: action.page.next, more: "idle" };
  }
}
