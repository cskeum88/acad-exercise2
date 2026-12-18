import { useCallback, useEffect, useRef, useState } from "react";
import { ask } from "./api/ask";
import { mockJamBike, mockLockBike, type ApiError, type Client, type FaultReport as FaultReportEntry, type LegalDocumentKind, type Me, type Rental } from "./api/client";
import { BikeCard } from "./BikeCard";
import { MyPlaceBar, useMyPlace } from "./campus/MyPlace";
import { distanceM, distanceText, nearestFirst } from "./campus/place";
import { CampusMap } from "./CampusMap";
import { extraErrorText, extraPaidNotice } from "./fare";
import { FaultReport } from "./fault/FaultReport";
import { awaitsOperator, withReport } from "./fault/fault";
import { ConsentCard } from "./legal/ConsentCard";
import { MockOutage } from "./MockOutage";
import { reservePause, runOutageTest, type OutageTest } from "./outage";
import { Loading } from "./Paged";
import { STEP_LABELS, errorText, nextAction, pollInterval, progress, rentalLabel } from "./rental";
import { RentalBody } from "./RentalBody";
import { cancelResultNotice, closedNotice, holdExpiredText, noticeNow, reserveNotice, type Notice } from "./reservation";
import type { useBikes } from "./useBikes";
import { useFeeRule } from "./useFeeRule";

type Props = {
  me: Me;
  client: Client;
  list: ReturnType<typeof useBikes>;
  active: boolean; // 지금 보이는 화면인가. 아니면 숨기기만 한다
  onLogout: () => void;
  onMeChange: () => void; // 적립금 잔액이나 동의할 문서가 바뀌었다
  onAgreed: (stillNeeded: LegalDocumentKind[]) => void;
};

// 자전거 화면: 지도, 예약, 이용, 영수증. 다른 화면을 보는 동안에도 떠 있으면서 계속 서버에 묻는다.
export function Home({ me, client, list, active, onLogout, onMeChange, onAgreed }: Props) {
  const { bikes, paused, loadBikes, nameOf } = list;
  const [known, setKnown] = useState(false); // 진행 중인 이용 건이 있는지 한 번이라도 들었다
  const [rental, setRental] = useState<Rental | null>(null);
  const [receipt, setReceipt] = useState<Rental | null>(null);
  const [lastId, setLastId] = useState<string | null>(null);
  const [picked, setPicked] = useState<string | null>(null);
  const [approvalSentFor, setApprovalSentFor] = useState<string | null>(null);
  const [extraSentFor, setExtraSentFor] = useState<string | null>(null); // 추가 요금 승인 결과를 기다리는 건
  const [expiredFor, setExpiredFor] = useState<string | null>(null); // 잠금 해제가 RESERVATION_EXPIRED 로 거절된 건
  const [said, setNotice] = useState<Notice | null>(null);
  const [busy, setBusy] = useState(false);
  const [now, setNow] = useState(() => Date.now());
  // 내 위치는 자전거를 고르고 찾아갈 때만 쓴다 (타는 동안, 영수증, 다른 화면에서는 쉰다).
  const finding = !receipt && (!rental || rental.state === "payment_pending" || rental.state === "reserved");
  const location = useMyPlace(finding && active);
  const feeRule = useFeeRule(client, picked);
  const heading = useRef<HTMLHeadingElement>(null);
  // 이 화면에서 취소했거나 끝났다고 이미 알린 건. 그 전에 떠난 조회 응답이 늦게 와도 그 건을 다시 띄우거나 다시 알리지 않는다.
  const endedHere = useRef(new Set<string>());

  // 취소·만료되거나 결제가 취소된 건: 보던 패널을 닫고 지도 위에 알린다.
  const close = useCallback(
    (last: Rental) => {
      endedHere.current.add(last.id);
      setNotice(closedNotice(last, approvalSentFor === last.id));
      if (last.state !== "cancelled") setPicked(null); // 고장 난 자전거는 고른 채로 두지 않는다
      setReceipt(null);
      onMeChange();
      void loadBikes();
    },
    [approvalSentFor, onMeChange, loadBikes],
  );

  const hasReceipt = receipt !== null;
  const loadCurrent = useCallback(async () => {
    const { data, response } = await client.GET("/api/v1/rentals/current");
    if (response.status === 401) return onLogout();
    if (!data && response.status !== 204) return; // 답을 듣지 못했다. 타고 있는 사람의 화면을 그대로 둔다
    setKnown(true);
    if (data && endedHere.current.has(data.id)) return;
    if (data && nextAction(data.state) !== "none") {
      setRental(data);
      setLastId(data.id);
      return;
    }
    if (!lastId || hasReceipt) return setRental(null);
    // 진행 중인 건이 끝났으면 한 번 가져와 영수증이나 취소·만료·결제 취소 알림을 보인다.
    // 그동안은 보던 패널을 둔다: 지도나 동의 카드가 잠깐 나타났다 사라지지 않는다.
    const last = data ?? (await client.GET("/api/v1/rentals/{rentalId}", { params: { path: { rentalId: lastId } } })).data;
    if (!last) return; // 다음 번에 다시 묻는다
    setRental((r) => (r?.id === lastId ? null : r));
    if (endedHere.current.has(lastId)) return;
    if (last.id === lastId && nextAction(last.state) === "receipt") {
      setReceipt(last);
      onMeChange();
      return;
    }
    if (last.id === lastId && nextAction(last.state) === "none") close(last);
    setExpiredFor(null);
    setLastId(null);
  }, [client, lastId, hasReceipt, close, onLogout, onMeChange]);

  const waitingExtra = rental !== null && extraSentFor === rental.id;
  useEffect(() => {
    void loadCurrent();
    const t = setInterval(() => void loadCurrent(), pollInterval(rental?.state, waitingExtra));
    return () => clearInterval(t);
  }, [loadCurrent, rental?.state, waitingExtra]);

  // 정산이 끝난 건은 위의 조회에 나오지 않는다. 영수증을 보는 동안 운영자가 고장 신고를 인정하면 결제가 취소되므로 따로 묻는다:
  // 이 화면을 열 때 한 번, 처리하지 않은 신고가 있으면 3초마다. 취소됐으면 영수증을 닫고 알린다.
  const receiptId = receipt?.id;
  const awaiting = receipt !== null && awaitsOperator(receipt);
  useEffect(() => {
    if (!receiptId || !active) return;
    let left = false; // 그사이 영수증을 닫았거나 새로 신고했으면 늦게 온 답은 버린다
    const look = async () => {
      const { data } = await ask(client.GET("/api/v1/rentals/{rentalId}", { params: { path: { rentalId: receiptId } } }));
      if (!data || left) return;
      if (nextAction(data.state) !== "none") return setReceipt(data);
      close(data);
      setLastId(null);
    };
    void look();
    const t = awaiting ? setInterval(() => void look(), pollInterval(undefined)) : undefined;
    return () => {
      left = true;
      clearInterval(t);
    };
  }, [client, receiptId, active, awaiting, close]);

  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(t);
  }, []);

  // failed 가 true 를 돌려주면 그 오류는 이미 처리한 것이다.
  async function run<T>(work: () => Promise<{ data?: T; error?: ApiError }>, done: (d: T) => void, failed?: (e: ApiError) => boolean) {
    setBusy(true);
    try {
      const { data, error } = await work();
      if (error) {
        if (!failed?.(error)) setNotice({ kind: "error", text: errorText(error.code, error.message, error.retryAt) });
      } else if (data !== undefined) {
        setNotice(null);
        done(data);
      }
    } finally {
      setBusy(false);
    }
  }

  const reserve = (bikeId: string) =>
    run(
      () => client.POST("/api/v1/rentals", { body: { bikeId } }),
      (r) => {
        setRental(r);
        setLastId(r.id);
        setReceipt(null);
        setExpiredFor(null);
        // 적립금으로 다 냈으면 결제창 없이 바로 예약됨이다.
        setNotice(reserveNotice(r));
        if (r.creditUsedKrw) onMeChange();
        void loadBikes();
      },
      (e) => {
        void loadBikes(); // RESERVATIONS_PAUSED 면 이 목록으로 알림이 뜨고 버튼이 꺼진다
        if (e.code === "UNPAID_FARE") void loadCurrent(); // 미수금 건의 영수증으로 간다. 거기서 추가 요금을 낸다
        if (e.code === "CONSENT_REQUIRED") onMeChange(); // 동의할 문서가 생겼다. 지도 대신 동의 카드가 나온다
        return false;
      },
    );

  const pay = (rentalId: string, authToken: string) =>
    run(async () => {
      const res = await client.POST("/api/v1/rentals/{rentalId}/payment", { params: { path: { rentalId } }, body: { authToken } });
      if (res.response.status === 202) setApprovalSentFor(rentalId);
      return res;
    }, setRental);

  // 반납 뒤 추가 요금 (3단계). 200: 정산 완료 → 영수증, 202: 승인 결과를 모름 → 서버 주기 작업이 마무리할 때까지 기다림.
  const payExtra = (rentalId: string, authToken: string) =>
    run(
      async () => {
        const res = await client.POST("/api/v1/rentals/{rentalId}/extra-payment", { params: { path: { rentalId } }, body: { authToken } });
        if (res.response.status === 202) setExtraSentFor(rentalId);
        return res;
      },
      (r) => {
        if (r.state === "due") return setRental(r);
        setRental(null);
        setReceipt(r);
        setNotice(extraPaidNotice(r));
      },
      (e) => {
        // 앞서 낸 결제를 확인하는 중이면 기다림으로 바꾼다. 그 밖의 오류는 미수금 그대로 다시 낼 수 있다.
        if (e.code === "PAYMENT_IN_PROGRESS") setExtraSentFor(rentalId);
        if (e.code === "NO_EXTRA_FARE") void loadCurrent();
        setNotice({ kind: e.code === "PAYMENT_IN_PROGRESS" ? "warn" : "error", text: extraErrorText(e.code, e.message) });
        return true;
      },
    );

  // bikeId 는 찍은 QR의 자전거 번호. 예약한 자전거가 아니면 서버가 WRONG_BIKE 로 거절하고 예약은 그대로 남는다.
  const unlock = (r: Rental, bikeId: string) =>
    run(
      () => client.POST("/api/v1/rentals/{rentalId}/unlock", { params: { path: { rentalId: r.id } }, body: { bikeId } }),
      setRental,
      (e) => {
        if (e.code !== "RESERVATION_EXPIRED") return false;
        // 만료 처리와 적립은 서버 주기 작업이 한다. 끝나면 조회가 알아채고 지도로 돌아간다.
        setExpiredFor(r.id);
        setNotice({ kind: "warn", text: holdExpiredText(r.prepayKrw, r.feeRule) });
        return true;
      },
    );

  // 모의 고장을 만든 뒤 잠금 해제를 요청한다: 자물쇠가 열리지 않아 1분 뒤 서버가 결제를 취소한다.
  async function jamAndUnlock(r: Rental) {
    setBusy(true);
    const ok = await mockJamBike(r.bikeId).catch(() => false);
    setBusy(false);
    if (ok) return unlock(r, r.bikeId);
    setNotice({ kind: "error", text: "모의 고장을 만들지 못해 잠금 해제를 요청하지 않았어요. 모의 연동에서만 쓸 수 있어요." });
  }

  const cancel = (r: Rental) =>
    run(
      () => client.POST("/api/v1/rentals/{rentalId}/cancel", { params: { path: { rentalId: r.id } } }),
      (ended) => {
        endedHere.current.add(r.id);
        setRental(null);
        setLastId(null);
        setReceipt(null);
        setPicked(null);
        setExpiredFor(null);
        setNotice(cancelResultNotice(ended));
        onMeChange();
        void loadBikes();
      },
      () => {
        // PAYMENT_IN_PROGRESS 등: 상태가 바뀌었을 수 있으니 다시 묻는다.
        void loadCurrent();
        return false;
      },
    );

  async function lockBike(bikeId: string) {
    setBusy(true);
    const ok = await mockLockBike(bikeId);
    setBusy(false);
    setNotice(ok ? null : { kind: "error", text: "모의 연동에서만 쓸 수 있어요. 실제 자전거는 자물쇠를 잠그면 반납돼요." });
    if (ok) void loadCurrent();
  }

  async function testOutage(test: OutageTest) {
    setBusy(true);
    setNotice(await runOutageTest(test));
    setBusy(false);
  }

  function again() {
    setRental(null);
    setReceipt(null);
    setLastId(null);
    setPicked(null);
    setNotice(null);
  }

  // 신고한 고장을 바로 보인다. 상태와 요금은 그대로다.
  function reported(f: FaultReportEntry) {
    setRental((r) => r && withReport(r, f));
    setReceipt((r) => r && withReport(r, f));
  }

  function agreed(stillNeeded: LegalDocumentKind[]) {
    setNotice(stillNeeded.length === 0 ? { kind: "ok", text: "동의했어요. 이제 예약할 수 있어요." } : null);
    heading.current?.focus(); // 누른 버튼이 카드와 함께 사라진다
    onAgreed(stillNeeded);
  }

  const free = bikes.filter((b) => b.available);
  const shown = rental ?? receipt;
  const notice = noticeNow(said, shown?.state);
  const pickedBike = free.find((b) => b.id === picked) ?? null;
  const balance = me.creditBalanceKrw ?? 0;
  const myPlace = finding && location.place.kind === "on" ? location.place.at : null;
  const pickedM = myPlace && pickedBike ? distanceM(myPlace, { x: pickedBike.mapX, y: pickedBike.mapY }) : null;
  // 동의는 새 예약에만 필요하다. 진행 중인 건과 영수증은 막지 않는다.
  const consent = !shown && me.consentsNeeded.length > 0;
  const pause = shown || consent ? null : reservePause(paused); // 지도 화면에서만 알린다

  return (
    <section className="screen home" hidden={!active} aria-labelledby="home-title">
      <h1 id="home-title" ref={heading} className="sr-only" tabIndex={-1}>
        자전거
      </h1>
      {notice?.kind === "error" && (
        <p className="message" role="alert">
          {notice.text}
        </p>
      )}
      <div role="status">{notice && notice.kind !== "error" && <p className={`message ${notice.kind}`}>{notice.text}</p>}</div>
      {/* 새 예약 중단 알림. 위의 알림과 따로 떴다 사라지므로 role 없이 aria-live 만 주고, 나타날 때 읽히도록 늘 그려 둔다. */}
      <div aria-live="polite">{pause && <p className="message warn">{pause.notice}</p>}</div>

      {!known && !shown ? (
        // 타고 있는 자전거가 있는지 듣기 전에는 지도도 동의 카드도 보이지 않는다.
        <div className="find">
          <Loading />
        </div>
      ) : shown ? (
        <section className="panel" aria-live="polite">
          <ol className="steps" aria-label="진행 단계">
            {progress(shown.state).map((s, i) => (
              <li key={STEP_LABELS[i]} className={s}>
                <span className="bar" />
                <span>{STEP_LABELS[i]}</span>
              </li>
            ))}
          </ol>
          <div className="card">
            <div className="card-head">
              <span className="title">{nameOf(shown.bikeId)}</span>
              <span className={shown.state === "payment_pending" || shown.state === "due" ? "chip warn" : "chip"}>{rentalLabel(shown)}</span>
            </div>
            <RentalBody
              key={`${shown.id}:${shown.state}`}
              r={shown}
              now={now}
              active={active}
              busy={busy}
              approvalSent={approvalSentFor === shown.id}
              extraSent={extraSentFor === shown.id}
              expired={expiredFor === shown.id}
              paused={paused}
              onPay={(token) => pay(shown.id, token)}
              onPayExtra={(token) => payExtra(shown.id, token)}
              mockDevice={me.mockDevice}
              onScan={() => setNotice(null)}
              onUnlock={(bikeId) => unlock(shown, bikeId)}
              onJam={() => jamAndUnlock(shown)}
              onCancel={() => cancel(shown)}
              onLock={() => lockBike(shown.bikeId)}
              onTestOutage={testOutage}
              onAgain={again}
            />
            <FaultReport key={shown.id} r={shown} now={now} client={client} say={setNotice} onReported={reported} />
          </div>
          <CampusMap bikes={bikes.filter((b) => b.id === shown.bikeId)} picked={null} highlight={shown.bikeId} me={myPlace} />
          {finding && <MyPlaceBar {...location} mockAllowed={me.mockDevice} />}
        </section>
      ) : consent ? (
        <div className="find">
          <ConsentCard client={client} needed={me.consentsNeeded} say={setNotice} onAgreed={agreed} onStale={onMeChange} />
        </div>
      ) : (
        <section className="find">
          <CampusMap bikes={free} picked={picked} onPick={setPicked} me={myPlace} />
          <p className="hint">이용 가능한 자전거 {free.length}대 · 표시를 눌러 고르세요</p>
          <MyPlaceBar {...location} mockAllowed={me.mockDevice} />
          {pickedBike ? (
            <BikeCard
              bike={pickedBike}
              distanceM={pickedM}
              rule={feeRule}
              balance={balance}
              pause={pause}
              busy={busy}
              onReserve={() => reserve(pickedBike.id)}
              onBack={() => setPicked(null)}
            />
          ) : (
            <ul className="bike-list">
              {nearestFirst(free, myPlace).map(({ bike: b, m }) => (
                <li key={b.id}>
                  <button type="button" className="bike-row" onClick={() => setPicked(b.id)}>
                    <span>
                      <strong>{b.name}</strong> <span className="sub">{b.id}</span>
                    </span>
                    <span className="sub">
                      {m !== null && `${distanceText(m)} · `}배터리 {b.batteryPercent}%
                    </span>
                  </button>
                </li>
              ))}
            </ul>
          )}
          {me.mockDevice && <MockOutage busy={busy} onTest={testOutage} />}
        </section>
      )}
    </section>
  );
}
