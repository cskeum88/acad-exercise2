import { useCallback } from "react";
import { ask } from "../api/ask";
import type { Client, Rental } from "../api/client";
import { koreanDateTime } from "../fare";
import { ScreenBox } from "../Nav";
import { PagedList, usePaged } from "../Paged";
import { rentalLabel } from "../rental";
import { historyHref } from "../route";
import { moneyText } from "./history";

type Props = { client: Client; nameOf: (bikeId: string) => string };

// 이용 내역(F12): 최근 예약부터. 화면을 열 때마다 새로 받는다. 줄을 누르면 영수증이 열린다.
export function HistoryScreen({ client, nameOf }: Props) {
  const fetchPage = useCallback(
    async (before?: string) => {
      const { data } = await ask(client.GET("/api/v1/rentals", { params: { query: { before } } }));
      return data ? { items: data.rentals, next: data.nextBefore } : null;
    },
    [client],
  );
  const paged = usePaged<Rental, string>(fetchPage);
  return (
    <ScreenBox id="history-title" title="이용 내역">
      <PagedList
        label="이용 내역"
        empty="아직 이용한 자전거가 없어요."
        of={paged}
        keyOf={(r) => r.id}
        row={(r) => (
          <a className="list-row" href={historyHref(r.id)}>
            <span className="row">
              <strong>{nameOf(r.bikeId)}</strong>
              <span className="state">{rentalLabel(r)}</span>
            </span>
            <span className="hint">{koreanDateTime(r.createdAt)} 예약</span>
            <span className="money">{moneyText(r)}</span>
          </a>
        )}
      />
    </ScreenBox>
  );
}
