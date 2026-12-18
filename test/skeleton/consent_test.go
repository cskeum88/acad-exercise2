package skeleton_test

// 8-3단계 약관·개인정보 동의 (docs/implementation-plan.md 2장 8단계, F16).
//
//   - 문서는 로그인 없이 보고, 동의는 로그인한 사람이 한다. 문서 파일은 실제로 나가는 config/legal-documents.json
//   - 동의하지 않으면 새 예약만 막힌다(CONSENT_REQUIRED). 새 판이 나와도 진행 중인 이용은 끝까지 간다
//   - 게시한 판이 아니면 하나도 기록하지 않는다(DOCUMENT_CHANGED)

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/domain/account"
	"campusmobility/internal/domain/rental"
	"campusmobility/internal/entry/public"
	"campusmobility/internal/wiring"
)

const shippedDocuments = "../../config/legal-documents.json"

func withDocuments(file string) func(*wiring.Config) {
	return func(c *wiring.Config) { c.LegalDocumentsFile = file }
}

// nextTerms is the shipped file with a new version of the terms.
func nextTerms(t *testing.T, version string) string {
	t.Helper()
	raw, err := os.ReadFile(shippedDocuments)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Documents []map[string]any `json:"documents"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if f.Documents[0]["kind"] != "terms" {
		t.Fatalf("the first document is %v", f.Documents[0]["kind"])
	}
	f.Documents[0]["version"], f.Documents[0]["body"] = version, []string{"고친 약관"}
	if raw, err = json.Marshal(f); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "legal-documents.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// documents reads the published documents without a login.
func (e *env) documents() []public.LegalDocument {
	e.t.Helper()
	res := e.call("", "GET", "/api/v1/legal-documents", nil, nil)
	expect(e.t, res, http.StatusOK, "")
	return decode[public.LegalDocumentList](e.t, res).Documents
}

func (e *env) consent(user string, docs ...public.ConsentedDocument) resp {
	return e.call(user, "POST", "/api/v1/consents", public.ConsentRequest{Documents: docs}, nil)
}

// agree consents to every published document that needs it, as the screen does.
func (e *env) agree(user string) {
	e.t.Helper()
	var docs []public.ConsentedDocument
	for _, d := range e.documents() {
		if d.ConsentRequired {
			docs = append(docs, public.ConsentedDocument{Kind: d.Kind, Version: d.Version})
		}
	}
	res := e.consent(user, docs...)
	expect(e.t, res, http.StatusOK, "")
	if got := decode[public.ConsentResult](e.t, res).Needed; len(got) != 0 {
		e.t.Fatalf("still needed after agreeing to all: %v", got)
	}
}

func (e *env) wantNeeded(when, user string, want ...public.LegalDocumentKind) {
	e.t.Helper()
	res := e.call(user, "GET", "/api/v1/me", nil, nil)
	expect(e.t, res, http.StatusOK, "")
	if got := decode[public.Me](e.t, res).ConsentsNeeded; !slices.Equal(got, want) {
		e.t.Fatalf("%s: consentsNeeded %v, want %v", when, got, want)
	}
}

// wantConsentRequired checks that a reservation is refused and leaves nothing behind.
func (e *env) wantConsentRequired(when, user, bike string) {
	e.t.Helper()
	rentals, ledger, free := e.count("rentals"), e.count("ledger_entries"), e.availableNow(bike)
	res := e.reserveRaw(user, bike)
	if res.status != http.StatusForbidden || codeOf(e.t, res) != "CONSENT_REQUIRED" {
		e.t.Fatalf("%s: %d %s, want 403 CONSENT_REQUIRED", when, res.status, res.body)
	}
	if r, l := e.count("rentals"), e.count("ledger_entries"); r != rentals || l != ledger || e.availableNow(bike) != free || !free {
		e.t.Fatalf("%s: the refused reservation left rentals %d → %d, ledger %d → %d, bike free %v → %v",
			when, rentals, r, ledger, l, free, e.availableNow(bike))
	}
}

// 문서를 로그인 없이 보고 → 동의 전에는 예약할 수 없고 → 동의하면 예약된다. 한 사람의 동의는 다른 사람의 것이 아니다.
func TestConsentBeforeTheFirstReservation(t *testing.T) {
	e := newEnvWith(t, withDocuments(shippedDocuments))
	docs := e.documents()
	var kinds []string
	for _, d := range docs {
		kinds = append(kinds, string(d.Kind))
		if d.Version == "" || d.Title == "" || len(d.Body) < 2 || !d.Draft || d.ConsentRequired != (d.Kind == public.Terms || d.Kind == public.PrivacyConsent) {
			t.Errorf("document %s: %+v", d.Kind, d)
		}
	}
	if want := []string{"terms", "privacy_consent", "privacy_policy", "business"}; !slices.Equal(kinds, want) {
		t.Fatalf("documents %v, want the file's order %v", kinds, want)
	}
	terms := public.ConsentedDocument{Kind: public.Terms, Version: docs[0].Version}
	privacy := public.ConsentedDocument{Kind: public.PrivacyConsent, Version: docs[1].Version}

	e.wantNeeded("new person", userA, public.Terms, public.PrivacyConsent)
	e.wantConsentRequired("no consent", userA, "B001")
	if n := e.count("ledger_entries"); n != 0 {
		t.Fatalf("%d ledger rows before any reservation", n)
	}

	// 하나만 동의하면 남은 하나 때문에 여전히 막힌다.
	res := e.consent(userA, terms)
	expect(t, res, http.StatusOK, "")
	if got := decode[public.ConsentResult](t, res).Needed; !slices.Equal(got, []public.LegalDocumentKind{public.PrivacyConsent}) {
		t.Fatalf("needed after the terms: %v", got)
	}
	e.wantNeeded("after the terms", userA, public.PrivacyConsent)
	e.wantConsentRequired("one of two", userA, "B001")

	res = e.consent(userA, privacy)
	expect(t, res, http.StatusOK, "")
	if !strings.Contains(string(res.body), `"needed":[]`) { // an empty list, never null
		t.Fatalf("all given: %s", res.body)
	}
	e.wantNeeded("all given", userA)

	// A 의 동의로 B 가 예약할 수는 없다.
	e.wantNeeded("another person", userB, public.Terms, public.PrivacyConsent)
	e.wantConsentRequired("another person", userB, "B001")
	if r := e.payReserved(userA, "B001"); r.BikeId != "B001" {
		t.Fatalf("reserved: %+v", r)
	}
	e.agree(userB)
	e.reserve(userB, "B002")

	// 누가 언제 어느 판에 동의했는지 남는다.
	var n int
	err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM consents c JOIN legal_documents d USING (kind, version)
		WHERE c.person_id = $1 AND c.agreed_at = $2 AND d.consent_required`, e.person(userA), e.clock.Now()).Scan(&n)
	if err != nil || n != 2 || e.count("consents") != 4 {
		t.Fatalf("%d consents of A (%v), %d in all; want 2 and 4", n, err, e.count("consents"))
	}
}

// 잘못된 요청은 아무것도 기록하지 않는다.
func TestConsentRefusals(t *testing.T) {
	e := newEnvWith(t, withDocuments(shippedDocuments))
	docs := e.documents()
	terms := public.ConsentedDocument{Kind: public.Terms, Version: docs[0].Version}
	privacy := public.ConsentedDocument{Kind: public.PrivacyConsent, Version: docs[1].Version}
	many := slices.Repeat([]public.ConsentedDocument{terms, privacy}, 5)

	expect(t, e.consent("", terms, privacy), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, e.consent(userA), http.StatusBadRequest, "BAD_REQUEST")
	expect(t, e.call(userA, "POST", "/api/v1/consents", map[string]any{"documents": []any{}}, nil), http.StatusBadRequest, "BAD_REQUEST")
	expect(t, e.call(userA, "POST", "/api/v1/consents", map[string]any{}, nil), http.StatusBadRequest, "BAD_REQUEST")
	expect(t, e.consent(userA, append(many, terms)...), http.StatusBadRequest, "BAD_REQUEST") // 11
	for name, wrong := range map[string]public.ConsentedDocument{
		"another version":       {Kind: public.Terms, Version: "2020-01-01"},
		"no version":            {Kind: public.Terms},
		"a document only shown": {Kind: public.PrivacyPolicy, Version: docs[2].Version},
		"an unknown kind":       {Kind: "marketing", Version: docs[0].Version},
		"NUL":                   {Kind: public.Terms, Version: "\x00"},
	} {
		if res := e.consent(userA, privacy, wrong); res.status != http.StatusConflict || codeOf(t, res) != "DOCUMENT_CHANGED" {
			t.Errorf("%s: %d %s, want 409 DOCUMENT_CHANGED", name, res.status, res.body)
		}
	}
	if n := e.count("consents"); n != 0 {
		t.Fatalf("%d consents recorded by refused requests", n)
	}
	e.wantNeeded("after the refusals", userA, public.Terms, public.PrivacyConsent)

	expect(t, e.consent(userA, many...), http.StatusOK, "") // 10, the same two again and again
	if n := e.count("consents"); n != 2 {
		t.Fatalf("%d consents, want 2", n)
	}
	e.wantNeeded("all given", userA)
}

// 새 판이 게시되어도 진행 중인 이용은 결제, 잠금 해제, 반납, 추가 요금 결제, 취소까지 간다. 다음 예약만 다시 동의한 뒤에 된다.
func TestNewDocumentVersionNeverStopsARentalInProgress(t *testing.T) {
	const userC, userD = "20260003", "20260004"
	first := newEnvWith(t, withDocuments(shippedDocuments))
	old := first.documents()[0]
	for _, u := range []string{userA, userB, userC, userD} {
		first.agree(u)
	}
	waiting := first.reserve(userA, "B001")               // 결제 확인 중
	owing := first.rideFor(userC, "B003", 47*time.Minute) // 미수금
	if owing.State != public.Due {
		t.Fatalf("after 47 minutes: %+v", owing)
	}
	// 47분이 지나 A 의 결제 시간이 끝났다. 다시 예약한다.
	first.checkDue()
	if got := first.rental(userA, waiting.Id); got.State != public.Cancelled {
		t.Fatalf("A's first reservation: %+v", got)
	}
	waiting = first.reserve(userA, "B002")
	held := first.payReserved(userB, "B004") // 예약됨

	e := first.restart(withDocuments(nextTerms(t, "v2")))
	if now := e.documents()[0]; now.Version != "v2" || now.Version == old.Version {
		t.Fatalf("published terms: %+v", now)
	}
	for _, u := range []string{userA, userB, userC, userD} {
		e.wantNeeded("after the new version", u, public.Terms)
	}
	e.wantConsentRequired("nothing in progress", userD, "B005")

	// A: 결제 → 잠금 해제 → 이용 → 반납 → 추가 요금. 모의 PG만 재시작 때 주문을 잊으므로 다시 알려 준다 (실제 PG는 기억한다).
	if _, err := e.app.MockPG.Prepare(context.Background(), waiting.Id, waiting.PrepayKrw); err != nil {
		t.Fatal(err)
	}
	expect(t, e.pay(userA, waiting.Id, pg.MockAuthOK), http.StatusOK, "")
	expect(t, e.unlock(userA, waiting.Id, "B002"), http.StatusAccepted, "")
	eventually(t, 5*time.Second, "in use", func() bool { return e.rental(userA, waiting.Id).State == public.InUse })
	// B: 취소하면 적립된다.
	if got := e.cancelled(userB, held.Id); *got.CreditedKrw != 1000 {
		t.Fatalf("B's cancellation: %+v", got)
	}
	e.clock.Advance(47 * time.Minute)
	if err := e.app.MockVendor.Lock("B002"); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "returned", func() bool { return e.rental(userA, waiting.Id).State == public.Due })
	for user, id := range map[string]string{userA: waiting.Id, userC: owing.Id} {
		expect(t, e.payExtra(user, id, pg.MockAuthOK), http.StatusOK, "")
		if got := e.rental(user, id); got.State != public.Settled {
			t.Fatalf("%s after the extra fare: %+v", user, got)
		}
		e.checkMoney(id)
	}

	// 그동안 아무도 새 판에 동의하지 않았다. 다음 예약은 다시 동의한 뒤에 된다.
	if n := e.count("consents WHERE version = 'v2'"); n != 0 {
		t.Fatalf("%d consents to v2 without anybody agreeing", n)
	}
	for _, u := range []string{userA, userB, userC} {
		e.wantConsentRequired("the next reservation", u, "B005")
	}
	expect(t, e.consent(userA, public.ConsentedDocument{Kind: public.Terms, Version: old.Version}), http.StatusConflict, "DOCUMENT_CHANGED")
	e.wantConsentRequired("the old version again", userA, "B005")
	res := e.consent(userA, public.ConsentedDocument{Kind: public.Terms, Version: "v2"})
	expect(t, res, http.StatusOK, "")
	if got := decode[public.ConsentResult](t, res).Needed; len(got) != 0 {
		t.Fatalf("needed after v2: %v", got)
	}
	e.reserve(userA, "B005")
	e.wantConsentRequired("B after A agreed", userB, "B006")

	// 옛 판에 동의한 기록도 남아 있다.
	if n := e.count("consents WHERE kind = 'terms' AND version <> 'v2'"); n != 4 {
		t.Fatalf("%d consents to the first terms left, want 4", n)
	}
}

// 문서 파일이 없는 시험용 설정: 문서도 필요한 동의도 없다 (빈 목록이고 null 이 아니다).
func TestNoDocumentsNoConsent(t *testing.T) {
	e := newEnv(t)
	if res := e.call("", "GET", "/api/v1/legal-documents", nil, nil); res.status != http.StatusOK || strings.TrimSpace(string(res.body)) != `{"documents":[]}` {
		t.Errorf("documents: %d %s", res.status, res.body)
	}
	if res := e.call(userA, "GET", "/api/v1/me", nil, nil); !strings.Contains(string(res.body), `"consentsNeeded":[]`) {
		t.Errorf("me: %s", res.body)
	}
	expect(t, e.consent(userA, public.ConsentedDocument{Kind: public.Terms, Version: "v1"}), http.StatusConflict, "DOCUMENT_CHANGED")
	e.reserve(userA, "B001")
}

// 문서에 적은 시간이 앱이 실제로 쓰는 값과 같다. 값을 바꾸면 문서도 새 판으로 고쳐야 한다.
func TestDocumentsStateTheRealRules(t *testing.T) {
	e := newEnvWith(t, withDocuments(shippedDocuments))
	text := map[public.LegalDocumentKind]string{}
	for _, d := range e.documents() {
		text[d.Kind] = strings.Join(d.Body, "\n")
	}
	cfg := wiring.DefaultConfig()
	hours := cfg.Rental.Hours
	for _, want := range []struct {
		kind public.LegalDocumentKind
		text string
	}{
		{public.Terms, fmt.Sprintf("평일 %02.0f시부터 %.0f시 전까지", hours.Open.Hours(), hours.Close.Hours())},
		{public.Terms, fmt.Sprintf("카드 결제는 %.0f분 안에", cfg.Rental.PaymentWindow.Minutes())},
		{public.Terms, fmt.Sprintf("그 자전거는 %.0f분 동안 다시 예약할 수 없습니다", account.ReserveCooldown.Minutes())},
		{public.Terms, fmt.Sprintf("요청하고 %.0f분이 지나도", cfg.Rental.UnlockWait.Minutes())},
		{public.Terms, fmt.Sprintf("이용이 끝난 뒤에도 %.0f시간까지", rental.FaultReportWindow.Hours())},
		{public.PrivacyPolicy, fmt.Sprintf("로그인은 %.0f시간이 지나면", cfg.SessionTTL.Hours())},
	} {
		if !strings.Contains(text[want.kind], want.text) {
			t.Errorf("%s does not say %q", want.kind, want.text)
		}
	}
}
