package account_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"campusmobility/internal/domain/account"
)

// 약관·개인정보 동의 (8-3단계, F16). 누가 언제 어느 판에 동의했는지 남고, 동의한 내용은 나중에 바뀌지 않는다.

// doc returns a document that is right for its kind.
func doc(kind, version string) account.Document {
	return account.Document{
		DocumentRef: account.DocumentRef{Kind: kind, Version: version}, Title: kind + " 제목", Body: []string{"첫 문단", "둘째 문단"},
		ConsentRequired: kind == "terms" || kind == "privacy_consent",
	}
}

// docsV returns the four documents, all with the version.
func docsV(version string) []account.Document {
	return []account.Document{doc("terms", version), doc("privacy_consent", version), doc("privacy_policy", version), doc("business", version)}
}

func ref(kind, version string) account.DocumentRef {
	return account.DocumentRef{Kind: kind, Version: version}
}

// service is a second account module on the same database, as after a restart.
func (f *fixture) service() *account.Service { return account.New(school{}, f.pool, f.clock, ttl) }

func (f *fixture) publish(s *account.Service, docs []account.Document) {
	f.t.Helper()
	if err := s.Publish(context.Background(), docs); err != nil {
		f.t.Fatalf("publish: %v", err)
	}
}

func (f *fixture) personID(loginID string) string {
	f.t.Helper()
	u, err := f.acct.DevLogin(context.Background(), loginID)
	if err != nil {
		f.t.Fatal(err)
	}
	return u.ID
}

func (f *fixture) wantNeeded(when string, s *account.Service, person string, want ...string) {
	f.t.Helper()
	got, err := s.ConsentsNeeded(context.Background(), person)
	if err != nil || !slices.Equal(got, want) {
		f.t.Fatalf("%s: needed %v (%v), want %v", when, got, err, want)
	}
}

// storedDocuments and storedConsents are whole tables as text, to show that nothing changed.
func (f *fixture) storedDocuments() string {
	f.t.Helper()
	return f.text(`SELECT coalesce(json_agg(d ORDER BY kind, version)::text, '') FROM legal_documents d`)
}

func (f *fixture) storedConsents() string {
	f.t.Helper()
	return f.text(`SELECT coalesce(json_agg(c ORDER BY person_id, kind, version)::text, '') FROM consents c`)
}

func (f *fixture) text(sql string) string {
	f.t.Helper()
	var s string
	if err := f.pool.QueryRow(context.Background(), sql).Scan(&s); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
	return s
}

func (f *fixture) agreedAt(person, kind, version string) time.Time {
	f.t.Helper()
	var at time.Time
	if err := f.pool.QueryRow(context.Background(), `SELECT agreed_at FROM consents WHERE person_id = $1 AND kind = $2 AND version = $3`,
		person, kind, version).Scan(&at); err != nil {
		f.t.Fatalf("consent of %s to %s %s: %v", person, kind, version, err)
	}
	return at
}

// ---- 문서 파일 ----

// 함께 나가는 파일: 읽히고, 모두 검토를 기다리는 초안이라고 본문에 적혀 있고, 모르는 사업자 정보는 빈칸으로 남아 있다.
func TestShippedDocuments(t *testing.T) {
	raw, err := os.ReadFile("../../../config/legal-documents.json")
	if err != nil {
		t.Fatal(err)
	}
	docs, err := account.ParseDocuments(raw)
	if err != nil {
		t.Fatal(err)
	}
	blank := regexp.MustCompile(`\[[^\[\]]*오픈 전에 (채움|정함)\]`)
	invented := regexp.MustCompile(`[0-9,]+ ?원|[0-9]{2,4}-[0-9]{3,4}-[0-9]{4}|[0-9]{3}-[0-9]{2}-[0-9]{5}|@|제 ?[0-9]+ ?조`)
	var kinds []string
	for _, d := range docs {
		kinds = append(kinds, d.Kind)
		text := strings.Join(d.Body, "\n")
		if !d.Draft || !strings.Contains(d.Body[0], "초안") || !strings.Contains(d.Body[0], "법률 검토") {
			t.Errorf("%s must say that it is a draft awaiting the legal review: draft %v, %q", d.Kind, d.Draft, d.Body[0])
		}
		if !blank.MatchString(text) {
			t.Errorf("%s has no blank to fill in before the opening", d.Kind)
		}
		// 요금 규칙 파일이 바꿀 수 있는 금액, 지어낸 번호·주소·조항이 없다.
		if m := invented.FindString(text); m != "" {
			t.Errorf("%s has %q: no amounts, numbers, addresses or law articles", d.Kind, m)
		}
	}
	if want := []string{"terms", "privacy_consent", "privacy_policy", "business"}; !slices.Equal(kinds, want) {
		t.Errorf("kinds %v, want %v", kinds, want)
	}
	for _, line := range docs[3].Body[1:] {
		if !regexp.MustCompile(`^[^:]+: \[[^\[\]]+\]$`).MatchString(line) {
			t.Errorf("business information must stay blank until it is known: %q", line)
		}
	}
}

// documentFile is a right file as a generic JSON value that tests break.
func documentFile() map[string]any {
	one := func(kind string, consent bool) any {
		return map[string]any{
			"kind": kind, "version": "v1", "title": "제목", "consentRequired": consent, "draft": false, "body": []any{"3 < 5 이고 5 > 3", "둘째"},
		}
	}
	return map[string]any{"documents": []any{one("business", false), one("terms", true), one("privacy_policy", false), one("privacy_consent", true)}}
}

func TestParseDocuments(t *testing.T) {
	raw, err := json.Marshal(documentFile())
	if err != nil {
		t.Fatal(err)
	}
	docs, err := account.ParseDocuments(append(raw, " \n"...))
	if err != nil || len(docs) != 4 {
		t.Fatalf("%d documents, %v", len(docs), err)
	}
	// 파일에 적은 순서 그대로, 문단은 그대로.
	d := docs[1]
	if docs[0].Kind != "business" || docs[0].ConsentRequired || d.Kind != "terms" || d.Version != "v1" || d.Title != "제목" ||
		!d.ConsentRequired || d.Draft || !slices.Equal(d.Body, []string{"3 < 5 이고 5 > 3", "둘째"}) {
		t.Fatalf("parsed: %+v", docs)
	}
	draft := documentFile()
	draft["documents"].([]any)[2].(map[string]any)["draft"] = true
	raw, _ = json.Marshal(draft)
	if docs, err = account.ParseDocuments(raw); err != nil || !docs[2].Draft || docs[1].Draft {
		t.Fatalf("draft: %+v %v", docs, err)
	}
}

// 틀린 파일은 통째로 거절하고 틀린 곳을 모두 알린다.
func TestParseDocumentsRefusals(t *testing.T) {
	set := func(i int, key string, value any) func(map[string]any) {
		return func(f map[string]any) { f["documents"].([]any)[i].(map[string]any)[key] = value }
	}
	drop := func(i int, key string) func(map[string]any) {
		return func(f map[string]any) { delete(f["documents"].([]any)[i].(map[string]any), key) }
	}
	without := func(i int) func(map[string]any) {
		return func(f map[string]any) { f["documents"] = slices.Delete(f["documents"].([]any), i, i+1) }
	}
	tests := []struct {
		name   string
		change func(map[string]any)
		want   string // the whole message when it starts with "="
	}{
		{"no documents", func(f map[string]any) { f["documents"] = []any{} },
			"=documents: terms is missing; documents: privacy_consent is missing; documents: privacy_policy is missing; documents: business is missing"},
		{"no business information", without(0), "=documents: business is missing"},
		{"no terms", without(1), "=documents: terms is missing"},
		{"no privacy policy", without(2), "=documents: privacy_policy is missing"},
		{"no privacy consent", without(3), "=documents: privacy_consent is missing"},
		{"unknown kind", func(f map[string]any) {
			f["documents"] = append(f["documents"].([]any), map[string]any{
				"kind": "marketing", "version": "v1", "title": "t", "consentRequired": true, "draft": false, "body": []any{"b"}})
		}, `=documents[4] marketing: unknown kind "marketing"`},
		{"a kind twice", func(f map[string]any) {
			docs := f["documents"].([]any)
			f["documents"] = append(docs, docs[1])
		}, "=documents[4] terms: is listed twice"},
		{"terms without consent", set(1, "consentRequired", false), "=documents[1] terms: consentRequired must be true"},
		{"privacy consent without consent", set(3, "consentRequired", false), "=documents[3] privacy_consent: consentRequired must be true"},
		{"consent to the policy", set(2, "consentRequired", true), "=documents[2] privacy_policy: consentRequired must be false"},
		{"consent to the business information", set(0, "consentRequired", true), "=documents[0] business: consentRequired must be false"},
		// 빠뜨린 값을 짐작하지 않는다: draft 를 빠뜨린 초안이 운영에 게시되면 안 된다.
		{"consentRequired not written", drop(2, "consentRequired"), "=documents[2] privacy_policy: consentRequired is missing"},
		{"draft not written", drop(1, "draft"), "=documents[1] terms: draft is missing"},
		{"version not written", drop(1, "version"), "=documents[1] terms: version is blank"},
		{"blank version", set(1, "version", " "), "=documents[1] terms: version is blank"},
		{"version with a space at the end", set(1, "version", "v1 "), "=documents[1] terms: version starts or ends with a space or a line break"},
		{"blank title", set(0, "title", "\t"), "=documents[0] business: title is blank"},
		{"no body", drop(1, "body"), "=documents[1] terms: body has no paragraph"},
		{"empty body", set(1, "body", []any{}), "=documents[1] terms: body has no paragraph"},
		{"blank paragraph", set(1, "body", []any{"첫 문단", " "}), "=documents[1] terms: body[1] is blank"},
		{"line break at the end of a paragraph", set(1, "body", []any{"첫 문단\n", "둘째"}), "=documents[1] terms: body[0] starts or ends with a space or a line break"},
		// 저장할 때 문단을 빈 줄로 잇는다. 문단 안의 빈 줄을 받으면 다른 본문이 같은 것으로 저장된다.
		{"empty line in a paragraph", set(1, "body", []any{"첫 문단\n\n둘째"}), "=documents[1] terms: body[0] has an empty line in it: make it two paragraphs"},
		{"tag in the body", set(1, "body", []any{"첫 문단", "<b>굵게</b>"}), "=documents[1] terms: body[1] has an HTML tag: plain text only"},
		{"closing tag", set(1, "body", []any{"끝</p>"}), "body[0] has an HTML tag"},
		{"comment", set(1, "body", []any{"<!-- 나중에 -->"}), "body[0] has an HTML tag"},
		{"script in the title", set(0, "title", "정보<script>"), "title has an HTML tag"},
		{"tag in the version", set(0, "version", "v1<br>"), "version has an HTML tag"},
		{"NUL in the body", set(1, "body", []any{"a\x00b"}), "=documents[1] terms: body[0] has a NUL character"},
		{"NUL in the title", set(1, "title", "\x00"), "title has a NUL character"},
		{"NUL in the version", set(1, "version", "v\x001"), "version has a NUL character"},
		{"unknown field of a document", set(1, "consentrequiredd", true), "consentrequiredd"},
		{"unknown field of the file", func(f map[string]any) { f["pages"] = 1 }, "pages"},
		{"every mistake at once", func(f map[string]any) {
			set(0, "title", "")(f)
			set(1, "consentRequired", false)(f)
			set(1, "body", []any{"", "<i>\x00"})(f)
			without(3)(f)
		}, "=documents[0] business: title is blank; documents[1] terms: consentRequired must be true; documents[1] terms: body[0] is blank; " +
			"documents[1] terms: body[1] has a NUL character; documents[1] terms: body[1] has an HTML tag: plain text only; documents: privacy_consent is missing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := documentFile()
			tt.change(f)
			raw, err := json.Marshal(f)
			if err != nil {
				t.Fatal(err)
			}
			docs, err := account.ParseDocuments(raw)
			if err == nil || docs != nil {
				t.Fatalf("accepted: %+v %v", docs, err)
			}
			whole, exact := strings.CutPrefix(tt.want, "=")
			if (exact && err.Error() != whole) || !strings.Contains(err.Error(), whole) {
				t.Errorf("got  %s\nwant %s", err, tt.want)
			}
		})
	}
	good, _ := json.Marshal(documentFile())
	for name, raw := range map[string]string{
		"not JSON": "약관", "empty": "", "a list": `[]`, "something after it": string(good) + " {}", "a number for a title": `{"documents":[{"title":1}]}`,
	} {
		if docs, err := account.ParseDocuments([]byte(raw)); err == nil || docs != nil || !strings.Contains(err.Error(), "not a document list") {
			t.Errorf("%s: %+v %v", name, docs, err)
		}
	}
}

// ---- 게시 ----

// 앱을 처음 켜면 네 문서가 시계 포트의 시각으로 저장된다. 같은 파일로 다시 켜면 아무것도 바뀌지 않고,
// 새 판은 옛 판 옆에 더해진다. 문서는 파일에 적은 순서로 보인다.
func TestPublish(t *testing.T) {
	f := setup(t, school{})
	first := f.clock.Now()
	v1 := docsV("v1")
	v1[0], v1[3] = v1[3], v1[0] // the file's order, not the order of kinds
	v1[1].Draft = true
	f.publish(f.acct, v1)

	got := f.acct.Documents()
	if len(got) != 4 || got[0].Kind != "business" || got[3].Kind != "terms" || !got[1].Draft || !slices.Equal(got[3].Body, v1[3].Body) {
		t.Fatalf("published: %+v", got)
	}
	var title, body string
	var consent, draft bool
	var at time.Time
	err := f.pool.QueryRow(context.Background(), `SELECT title, body, consent_required, draft, published_at FROM legal_documents
		WHERE kind = 'privacy_consent' AND version = 'v1'`).Scan(&title, &body, &consent, &draft, &at)
	if err != nil || title != "privacy_consent 제목" || body != "첫 문단\n\n둘째 문단" || !consent || !draft || !at.Equal(first) {
		t.Fatalf("stored: %q %q consent %v draft %v at %s (%v)", title, body, consent, draft, at, err)
	}
	if n := f.count(`SELECT count(*) FROM legal_documents WHERE published_at = $1`, first); n != 4 {
		t.Fatalf("%d documents published at %s, want 4", n, first)
	}

	before := f.storedDocuments()
	f.clock.Advance(time.Hour)
	f.publish(f.service(), v1)
	if after := f.storedDocuments(); after != before {
		t.Fatalf("a restart with the same file changed the documents:\nbefore %s\nafter  %s", before, after)
	}

	// 약관만 새 판: 한 줄이 더해지고 옛 판은 그대로다.
	f.clock.Advance(time.Hour)
	next := docsV("v1")
	next[0] = doc("terms", "v2")
	next[0].Body = []string{"고친 문단"}
	next[1].Draft = true
	s := f.service()
	f.publish(s, next)
	if n := f.count(`SELECT count(*) FROM legal_documents`); n != 5 {
		t.Fatalf("%d versions stored, want 5", n)
	}
	if n := f.count(`SELECT count(*) FROM legal_documents WHERE kind = 'terms' AND version = 'v2' AND body = '고친 문단' AND published_at = $1`, f.clock.Now()); n != 1 {
		t.Fatal("the new version is not stored with its own time")
	}
	if n := f.count(`SELECT count(*) FROM legal_documents WHERE published_at = $1`, first); n != 4 {
		t.Fatalf("%d documents of the first start left, want 4", n)
	}
	if got := s.Documents()[0]; got.Version != "v2" || !slices.Equal(got.Body, next[0].Body) {
		t.Fatalf("published now: %+v", got)
	}

	// 옛 판으로 되돌려도 된다: 같은 내용이면 새로 저장하지 않는다.
	back := f.service()
	f.publish(back, v1)
	if got := back.Documents()[3]; got.Version != "v1" || f.count(`SELECT count(*) FROM legal_documents`) != 5 {
		t.Fatalf("going back to v1: %+v", got)
	}
}

// 판은 그대로 두고 내용을 바꾸면 켜지지 않는다: 이미 동의한 사람이 다른 내용에 동의한 것이 된다.
// 어느 문서인지 알리고, 같은 파일의 다른 새 판도 저장하지 않는다.
func TestPublishRefusesAChangedText(t *testing.T) {
	f := setup(t, school{})
	f.publish(f.acct, docsV("v1"))
	before := f.storedDocuments()
	f.clock.Advance(time.Hour)
	for _, tt := range []struct {
		name   string
		change func(*account.Document)
		want   string
	}{
		{"title", func(d *account.Document) { d.Title = "새 제목" }, "another title:"},
		{"one letter of the body", func(d *account.Document) { d.Body = []string{"첫 문단", "둘째 문단."} }, "another body:"},
		{"paragraphs the other way round", func(d *account.Document) { d.Body = []string{"둘째 문단", "첫 문단"} }, "another body:"},
		{"a paragraph less", func(d *account.Document) { d.Body = d.Body[:1] }, "another body:"},
		{"consentRequired", func(d *account.Document) { d.ConsentRequired = !d.ConsentRequired }, "another consentRequired:"},
		{"draft", func(d *account.Document) { d.Draft = !d.Draft }, "another draft:"},
		{"title and draft", func(d *account.Document) { d.Title, d.Draft = "새 제목", true }, "another title, draft:"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			docs := docsV("v1")
			tt.change(&docs[1])
			docs[0].Version, docs[2].Version, docs[3].Version = "v2", "v2", "v2" // stored before and after the changed one
			s := f.service()
			err := s.Publish(context.Background(), docs)
			if err == nil {
				t.Fatal("accepted")
			}
			for _, want := range []string{`privacy_consent version "v1"`, tt.want, "new version"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%q does not mention %q", err, want)
				}
			}
			if len(s.Documents()) != 0 {
				t.Errorf("a refused file is published: %+v", s.Documents())
			}
			if after := f.storedDocuments(); after != before {
				t.Errorf("a refused file was stored:\nbefore %s\nafter  %s", before, after)
			}
		})
	}

	// 바뀐 문서가 여럿이면 모두 알린다.
	docs := docsV("v1")
	docs[0].Title, docs[3].Title = "새 제목", "새 제목"
	if err := f.service().Publish(context.Background(), docs); err == nil || !strings.Contains(err.Error(), "terms version") || !strings.Contains(err.Error(), "business version") {
		t.Errorf("two changed documents: %v", err)
	}
}

// 두 서버가 동시에 켜져도 판마다 한 줄이고 둘 다 켜진다. 내용이 다르면 한쪽만 켜진다.
func TestPublishAtOnce(t *testing.T) {
	f := setup(t, school{})
	start := func(files ...[]account.Document) []error {
		t.Helper()
		errs := make([]error, len(files))
		gate := make(chan struct{})
		var wg sync.WaitGroup
		for i, docs := range files {
			s := f.service()
			wg.Go(func() {
				<-gate
				errs[i] = s.Publish(context.Background(), docs)
			})
		}
		close(gate)
		wg.Wait()
		return errs
	}
	for _, version := range []string{"a", "b", "c", "d", "e", "f"} {
		other := docsV(version)
		slices.Reverse(other) // the same documents in another order must not deadlock
		for i, err := range start(docsV(version), other, docsV(version), other) {
			if err != nil {
				t.Fatalf("start %d with version %s: %v", i, version, err)
			}
		}
		if n := f.count(`SELECT count(*) FROM legal_documents WHERE version = $1`, version); n != 4 {
			t.Fatalf("version %s: %d rows, want 4", version, n)
		}
	}

	changed := docsV("z")
	changed[2].Body = []string{"다른 내용"}
	errs := start(docsV("z"), changed)
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("two texts under one version: %v and %v, want exactly one refused", errs[0], errs[1])
	}
	if n := f.count(`SELECT count(*) FROM legal_documents WHERE version = 'z'`); n != 4 {
		t.Fatalf("version z: %d rows, want 4", n)
	}
}

// ---- 동의 ----

func TestGiveConsents(t *testing.T) {
	f := setup(t, school{})
	ctx := context.Background()
	a, b := f.personID("20260001"), f.personID("20260002")

	// 게시한 문서가 없으면 필요한 동의도 없다.
	f.wantNeeded("nothing published", f.acct, a)
	if _, err := f.acct.GiveConsents(ctx, a, []account.DocumentRef{ref("terms", "v1")}); !errors.Is(err, account.ErrDocumentChanged) {
		t.Fatalf("consent to an unpublished document: %v", err)
	}

	docs := docsV("v1")
	docs[0], docs[1] = docs[1], docs[0] // 파일 순서: 개인정보 동의, 약관
	f.publish(f.acct, docs)
	f.wantNeeded("new person", f.acct, a, "privacy_consent", "terms")

	// 하나만 동의하면 나머지가 남는다.
	first := f.clock.Now()
	needed, err := f.acct.GiveConsents(ctx, a, []account.DocumentRef{ref("privacy_consent", "v1")})
	if err != nil || !slices.Equal(needed, []string{"terms"}) {
		t.Fatalf("after one consent: %v %v", needed, err)
	}
	f.wantNeeded("after one consent", f.acct, a, "terms")
	if at := f.agreedAt(a, "privacy_consent", "v1"); !at.Equal(first) {
		t.Fatalf("agreed at %s, want the clock port's %s", at, first)
	}

	// 다시 동의해도 처음 시각을 지키고, 같은 문서를 두 번 보내도 된다.
	f.clock.Advance(time.Minute)
	second := f.clock.Now()
	needed, err = f.acct.GiveConsents(ctx, a, []account.DocumentRef{ref("terms", "v1"), ref("privacy_consent", "v1"), ref("terms", "v1")})
	if err != nil || len(needed) != 0 {
		t.Fatalf("after both: %v %v", needed, err)
	}
	if at := f.agreedAt(a, "privacy_consent", "v1"); !at.Equal(first) {
		t.Fatalf("agreeing again moved the time to %s", at)
	}
	if at := f.agreedAt(a, "terms", "v1"); !at.Equal(second) {
		t.Fatalf("terms agreed at %s, want %s", at, second)
	}
	f.wantNeeded("all given", f.acct, a)
	if n := f.count(`SELECT count(*) FROM consents`); n != 2 {
		t.Fatalf("%d consents, want 2", n)
	}

	// 한 사람의 동의는 다른 사람의 것이 아니다.
	f.wantNeeded("another person", f.acct, b, "privacy_consent", "terms")
	if _, err := f.acct.GiveConsents(ctx, b, []account.DocumentRef{ref("terms", "v1")}); err != nil {
		t.Fatal(err)
	}
	f.wantNeeded("another person after the terms", f.acct, b, "privacy_consent")
	f.wantNeeded("the first person", f.acct, a)

	// 새 판이 나오면 그 문서만 다시 동의한다. 옛 동의 기록은 남는다.
	next := docsV("v1")
	next[0].Version = "v2"
	s := f.service()
	f.publish(s, next)
	f.wantNeeded("new version of the terms", s, a, "terms")
	f.clock.Advance(time.Minute)
	if needed, err := s.GiveConsents(ctx, a, []account.DocumentRef{ref("terms", "v2")}); err != nil || len(needed) != 0 {
		t.Fatalf("consent to v2: %v %v", needed, err)
	}
	if v1, v2 := f.agreedAt(a, "terms", "v1"), f.agreedAt(a, "terms", "v2"); !v1.Equal(second) || !v2.Equal(f.clock.Now()) {
		t.Fatalf("v1 agreed at %s, v2 at %s", v1, v2)
	}
}

// 지금 게시한 판이 아니거나 동의할 문서가 아니면, 함께 보낸 맞는 문서까지 하나도 기록하지 않는다.
func TestWrongConsentRecordsNothing(t *testing.T) {
	f := setup(t, school{})
	a := f.personID("20260001")
	f.publish(f.acct, docsV("v1"))
	s := f.service()
	next := docsV("v1")
	next[0].Version = "v2"
	f.publish(s, next)

	right := ref("privacy_consent", "v1")
	for name, refs := range map[string][]account.DocumentRef{
		"the version before":     {right, ref("terms", "v1")},
		"a version never seen":   {right, ref("terms", "v3")},
		"an empty version":       {right, ref("terms", "")},
		"a document only shown":  {right, ref("privacy_policy", "v1")},
		"another one only shown": {right, ref("business", "v1")},
		"an unknown kind":        {right, ref("marketing", "v1")},
		"right and wrong terms":  {right, ref("terms", "v2"), ref("terms", "v1")},
		"the wrong one first":    {ref("terms", "v1"), right},
	} {
		needed, err := s.GiveConsents(context.Background(), a, refs)
		if !errors.Is(err, account.ErrDocumentChanged) || needed != nil {
			t.Errorf("%s: %v %v, want ErrDocumentChanged", name, needed, err)
		}
		if got := f.storedConsents(); got != "" {
			t.Fatalf("%s: recorded %s", name, got)
		}
	}
	f.wantNeeded("after the refusals", s, a, "terms", "privacy_consent")

	// 없는 사람의 동의는 남지 않는다 (DB의 외래 키).
	if _, err := s.GiveConsents(context.Background(), "p_0000000000000000", []account.DocumentRef{right}); err == nil || errors.Is(err, account.ErrDocumentChanged) {
		t.Errorf("unknown person: %v", err)
	}
	if got := f.storedConsents(); got != "" {
		t.Fatalf("unknown person: recorded %s", got)
	}
}

// 함께 보낸 동의는 모두 남거나 하나도 남지 않는다: 둘째를 적다 실패하면 첫째도 없다.
func TestConsentsAreRecordedTogether(t *testing.T) {
	f := setup(t, school{})
	ctx := context.Background()
	f.publish(f.acct, docsV("v1"))
	a := f.personID("20260001")
	if _, err := f.pool.Exec(ctx, `
		CREATE FUNCTION disk_full() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'disk full'; END $$;
		CREATE TRIGGER disk_full BEFORE INSERT ON consents FOR EACH ROW WHEN (NEW.kind = 'privacy_consent') EXECUTE FUNCTION disk_full();`); err != nil {
		t.Fatal(err)
	}
	if needed, err := f.acct.GiveConsents(ctx, a, []account.DocumentRef{ref("terms", "v1"), ref("privacy_consent", "v1")}); err == nil ||
		!strings.Contains(err.Error(), "disk full") || needed != nil {
		t.Fatalf("needed %v, %v; want the failure of the second consent", needed, err)
	}
	if got := f.storedConsents(); got != "" {
		t.Fatalf("half of the consents stayed: %s", got)
	}
	f.wantNeeded("after the failure", f.acct, a, "terms", "privacy_consent")
}

// 단추를 여러 번 눌러 동시에 와도 모두 성공하고 문서마다 한 줄이다. 보낸 순서가 달라도 서로 막지 않는다.
func TestConcurrentConsents(t *testing.T) {
	f := setup(t, school{})
	f.publish(f.acct, docsV("v1"))
	const taps = 10
	for _, loginID := range []string{"20260001", "20260002", "20260003", "20260004", "20260005"} {
		person := f.personID(loginID)
		errs, needed := make([]error, taps), make([][]string, taps)
		gate := make(chan struct{})
		var wg sync.WaitGroup
		for i := range taps {
			refs := []account.DocumentRef{ref("terms", "v1"), ref("privacy_consent", "v1")}
			if i%2 == 1 {
				slices.Reverse(refs)
			}
			wg.Go(func() {
				<-gate
				needed[i], errs[i] = f.acct.GiveConsents(context.Background(), person, refs)
			})
		}
		close(gate)
		wg.Wait()
		for i := range taps {
			if errs[i] != nil || len(needed[i]) != 0 {
				t.Fatalf("tap %d: needed %v, %v", i, needed[i], errs[i])
			}
		}
		if n := f.count(`SELECT count(*) FROM consents WHERE person_id = $1`, person); n != 2 {
			t.Fatalf("%d consents after %d taps, want 2", n, taps)
		}
	}
}

// 개인정보를 파기해도 동의 기록은 그대로 남는다. 같은 학번으로 다시 로그인한 사람은 새로 동의한다.
func TestEraseKeepsConsents(t *testing.T) {
	f := setup(t, school{"a": {UserID: "20260001", Name: "학생 A", Role: "student"}})
	ctx := context.Background()
	f.publish(f.acct, docsV("v1"))
	_, a := f.login("a")
	if _, err := f.acct.GiveConsents(ctx, a.ID, []account.DocumentRef{ref("terms", "v1"), ref("privacy_consent", "v1")}); err != nil {
		t.Fatal(err)
	}
	before := f.storedConsents()
	if strings.Contains(before, "20260001") || strings.Contains(before, "학생 A") || !strings.Contains(before, a.ID) {
		t.Fatalf("consents must name the person id only: %s", before)
	}
	f.clock.Advance(time.Hour)
	if err := f.acct.Erase(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if after := f.storedConsents(); after != before {
		t.Fatalf("erasing changed the consents:\nbefore %s\nafter  %s", before, after)
	}
	if n := f.count(`SELECT count(*) FROM people WHERE id = $1 AND login_id IS NULL AND name IS NULL AND erased_at = $2`, a.ID, f.clock.Now()); n != 1 {
		t.Fatal("the person is not erased")
	}
	_, back := f.login("a")
	f.wantNeeded("the same 학번 after the erasure", f.acct, back.ID, "terms", "privacy_consent")
}

// ---- 예약 제한 ----

// 동의가 없으면 미수금이나 재예약 제한보다 먼저 막는다. 동의하면 남은 이유가 보인다.
func TestReservationLimitAsksForConsentFirst(t *testing.T) {
	f := setup(t, school{})
	ctx := context.Background()
	a, b := f.personID("20260001"), f.personID("20260002")
	now := f.clock.Now()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	check := func(when, person, bike string, want account.Limit) {
		t.Helper()
		got, err := f.acct.ReservationLimit(ctx, person, bike, now)
		if err != nil || got.Allowed != want.Allowed || got.ConsentNeeded != want.ConsentNeeded || got.UnpaidFare != want.UnpaidFare ||
			!got.RetryAt.Equal(want.RetryAt) {
			t.Fatalf("%s: %+v %v, want %+v", when, got, err, want)
		}
	}
	exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES ('B001', 'a', 0, 0, 90), ('B002', 'b', 0, 0, 90)`)
	exec(`INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, fee_rule_version, created_at, payment_deadline, updated_at, ended_at, end_reason)
		VALUES ('r1', $1, 'B001', 'cancelled', 1000, 1, $2, $2, $2, $2, 'cancelled_by_user')`, a, now)
	exec(`INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, fee_rule_version, created_at, payment_deadline, updated_at)
		VALUES ('r2', $1, 'B002', 'due', 1000, 1, $2, $2, $2)`, a, now)
	check("nothing published", a, "B001", account.Limit{UnpaidFare: true})
	check("nothing published, another person", b, "B001", account.Limit{Allowed: true})

	f.publish(f.acct, docsV("v1"))
	consent := account.Limit{ConsentNeeded: true}
	check("no consent, a fare owed", a, "B002", consent)
	exec(`UPDATE rentals SET state = 'settled' WHERE id = 'r2'`)
	check("no consent, the cooldown bike", a, "B001", consent)
	check("no consent, nothing else", b, "B001", consent)
	if _, err := f.acct.GiveConsents(ctx, a, []account.DocumentRef{ref("terms", "v1")}); err != nil {
		t.Fatal(err)
	}
	check("one of two consents", a, "B002", consent)
	if _, err := f.acct.GiveConsents(ctx, a, []account.DocumentRef{ref("privacy_consent", "v1")}); err != nil {
		t.Fatal(err)
	}
	check("agreed, the cooldown bike", a, "B001", account.Limit{RetryAt: now.Add(account.ReserveCooldown)})
	check("agreed, another bike", a, "B002", account.Limit{Allowed: true})
	exec(`UPDATE rentals SET state = 'due' WHERE id = 'r2'`)
	check("agreed, a fare owed", a, "B002", account.Limit{UnpaidFare: true})
	check("another person still has to agree", b, "B002", consent)
}
