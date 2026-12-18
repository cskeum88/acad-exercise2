import { useCallback, useState } from "react";
import { ask } from "../api/ask";
import type { Client, CreditEntry } from "../api/client";
import { koreanDateTime } from "../fare";
import { ScreenBox } from "../Nav";
import { PagedList, usePaged } from "../Paged";
import { won } from "../rental";
import { historyHref } from "../route";
import { CREDIT_HINT, creditReason, signedWon } from "./credits";

type Props = { client: Client; nameOf: (bikeId: string) => string; onOpen: () => void };

// 적립금 화면(F13): 잔액과 내역. 줄을 누르면 그 이용 건의 영수증이 열린다.
// onOpen: 윗줄의 잔액도 같은 값이 되도록 내 정보를 다시 받는다.
export function CreditsScreen({ client, nameOf, onOpen }: Props) {
  const [balance, setBalance] = useState<number | null>(null);
  const fetchPage = useCallback(
    async (before?: number) => {
      if (before === undefined) onOpen();
      const { data } = await ask(client.GET("/api/v1/credits", { params: { query: { before } } }));
      if (!data) return null;
      setBalance(data.balanceKrw);
      return { items: data.entries, next: data.nextBefore };
    },
    [client, onOpen],
  );
  const paged = usePaged<CreditEntry, number>(fetchPage);
  return (
    <ScreenBox id="credits-title" title="적립금">
      <div className="card">
        {paged.list.status === "ready" && balance !== null && (
          <p className="balance">
            <span className="hint">지금 쓸 수 있는 적립금</span>
            <span className="big">{won(balance)}</span>
          </p>
        )}
        <p className="body">{CREDIT_HINT}</p>
      </div>
      <PagedList
        label="적립금 내역"
        empty="아직 적립금을 받거나 쓴 적이 없어요."
        of={paged}
        keyOf={(e) => e.no}
        row={(e) => (
          <a className="list-row" href={historyHref(e.rentalId)}>
            <span className="row">
              <strong>{creditReason(e)}</strong>
              <strong className={e.kind === "earned" ? "plus" : undefined}>{signedWon(e)}</strong>
            </span>
            <span className="row">
              <span className="hint">
                {nameOf(e.bikeId)} · {koreanDateTime(e.at)}
              </span>
              <span className="hint">잔액 {won(e.balanceKrw)}</span>
            </span>
          </a>
        )}
      />
    </ScreenBox>
  );
}
