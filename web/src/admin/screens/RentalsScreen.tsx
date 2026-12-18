import { useCallback, useEffect, useRef, useState, type FormEvent } from "react";
import { EMPTY_SEARCH, STATE_GROUPS, moneyText, rideText, searchBody, type SearchForm, type StateGroup } from "../rentals";
import { rentalHref } from "../route";
import { usePages, type Session } from "../session";
import type { Rental, RentalList } from "../types";
import { Field, Problem, RentalStatus, Screen, when } from "../ui";
import { RentalDetailScreen } from "./RentalDetailScreen";

const pageOf = (d: RentalList) => ({ items: d.rentals, next: d.next });

// 이용 이력 (F23). 이용 건을 보고 돌아와도 찾던 조건과 목록이 남도록 여기서 들고 있는다.
// 학번·교번은 이 탭이 떠 있는 동안 메모리에만 있다: 주소, 브라우저 저장소, 콘솔에 남기지 않고, 탭을 떠나면 사라진다.
export function RentalsScreen({ session, rentalId }: { session: Session; rentalId: string | null }) {
  const { client } = session;
  const request = useCallback(
    (form: SearchForm, before?: string) => client.POST("/admin/api/v1/rentals/search", { params: {}, body: searchBody(form, before) }),
    [client],
  );
  const pages = usePages<SearchForm, RentalList, Rental, string>(session, request, pageOf);
  const [form, setForm] = useState(EMPTY_SEARCH);
  const outdated = useRef(true); // 처음이거나, 이용 건을 바꾼 뒤라 목록을 다시 받아야 한다

  const { find, refresh } = pages;
  const listShown = rentalId === null;
  useEffect(() => {
    if (!listShown || !outdated.current) return;
    outdated.current = false;
    void (refresh() ?? find(EMPTY_SEARCH));
  }, [listShown, find, refresh]);

  if (rentalId !== null) return <RentalDetailScreen key={rentalId} session={session} rentalId={rentalId} onChanged={() => (outdated.current = true)} />;

  async function submit(e: FormEvent) {
    e.preventDefault();
    await find({ ...form });
  }

  const { items, next, error, busy, at, more } = pages;
  return (
    <Screen title="이용 이력" at={at} busy={busy} onRefresh={refresh}>
      <form className="filters" onSubmit={submit} aria-label="이용 이력 찾기" autoComplete="off">
        <Field id="search-login" label="학번·교번">
          <input id="search-login" maxLength={50} autoComplete="off" spellCheck={false} value={form.loginId} onChange={(e) => setForm({ ...form, loginId: e.target.value })} />
        </Field>
        <Field id="search-bike" label="자전거 번호">
          <input
            id="search-bike"
            maxLength={50}
            autoComplete="off"
            spellCheck={false}
            placeholder="B001"
            value={form.bikeId}
            onChange={(e) => setForm({ ...form, bikeId: e.target.value })}
          />
        </Field>
        <Field id="search-state" label="상태">
          <select id="search-state" value={form.group} onChange={(e) => setForm({ ...form, group: e.target.value as StateGroup })}>
            {STATE_GROUPS.map((g) => (
              <option key={g.id} value={g.id}>
                {g.label}
              </option>
            ))}
          </select>
        </Field>
        <button type="submit">찾기</button>
      </form>
      <p className="hint">목록에는 누구의 것인지 나오지 않아요. 학번·교번으로 찾으면 그 사람을 봤다고 감사 기록에 남아요.</p>
      <Problem text={error} />
      {items && items.length === 0 && <p className="body">조건에 맞는 이용 건이 없어요.</p>}
      {items && items.length > 0 && <RentalTable rentals={items} />}
      {next !== undefined && (
        <button type="button" className="secondary more" disabled={busy} onClick={() => more(next)}>
          더 보기
        </button>
      )}
    </Screen>
  );
}

function RentalTable({ rentals }: { rentals: readonly Rental[] }) {
  return (
    <div className="table-box">
      <table className="table wide">
        <thead>
          <tr>
            <th scope="col">예약한 시각</th>
            <th scope="col">자전거</th>
            <th scope="col">상태</th>
            <th scope="col">이용 시간</th>
            <th scope="col">돈</th>
            <th scope="col">
              <span className="sr-only">자세히</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {rentals.map((r) => (
            <tr key={r.id} data-rental={r.id}>
              <td data-label="예약한 시각" className="time">
                {when(r.createdAt)}
              </td>
              <td data-label="자전거" className="mono">
                {r.bikeId}
              </td>
              <td data-label="상태">
                <RentalStatus rental={r} />
              </td>
              <td data-label="이용 시간">{rideText(r) || <span className="sub">—</span>}</td>
              <td data-label="돈" className="text">
                {moneyText(r)}
              </td>
              <td data-label="자세히">
                <a className="text-link" href={rentalHref(r.id)} aria-label={`${when(r.createdAt)} ${r.bikeId} 자세히`}>
                  자세히
                </a>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
