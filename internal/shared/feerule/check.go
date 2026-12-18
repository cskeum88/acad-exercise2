package feerule

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// The fee rule file (FEE_RULES_FILE, default config/fee-rules.json) is JSON
// with one object per device kind. The MVP has only bike, which is required:
//
//	{ "bike": { "baseMinutes": 30, "baseKrw": 1000, "unitMinutes": 10,
//	            "unitKrw": 300, "maxKrw": 20000, "holdMinutes": 5 } }
//
// Every field is required and a whole number. Unknown kinds, unknown fields,
// a field written twice and anything after the object are errors, so a typo
// never passes silently. Each value must lie within the bounds below
// (validation-report.md R014: 금액의 상한·하한), and amounts are whole tens of won.

// MaxFileBytes is the largest fee rule file read. The real file is a few
// hundred bytes; anything far larger is not a fee rule file.
const MaxFileBytes = 64 << 10

// Kinds of device in the file.
const KindBike = "bike"

var kinds = []string{KindBike}

// field is one value of a device kind's rule and its bounds.
type field struct {
	name     string
	unit     string // "분" or "원"
	min, max int64
	tens     bool // amounts are whole tens of won
}

// fields lists the fields in file order with their bounds (R014).
//
//	baseMinutes  1–240 분       선결제로 탈 수 있는 시간
//	baseKrw      100–50,000 원  선결제 금액 (PG 최소 결제 금액 100원)
//	unitMinutes  1–120 분       추가 요금 단위
//	unitKrw      0–50,000 원    단위마다 붙는 추가 요금 (0: 추가 요금 없음)
//	maxKrw       baseKrw–200,000 원  이용 건마다 최대 요금 (기본 요금보다 작을 수 없다)
//	holdMinutes  1–30 분        결제한 뒤 예약 유지 시간
var fields = []field{
	{name: "baseMinutes", unit: "분", min: 1, max: 240},
	{name: "baseKrw", unit: "원", min: 100, max: 50_000, tens: true},
	{name: "unitMinutes", unit: "분", min: 1, max: 120},
	{name: "unitKrw", unit: "원", min: 0, max: 50_000, tens: true},
	{name: "maxKrw", unit: "원", min: 100, max: 200_000, tens: true}, // 하한은 baseKrw
	{name: "holdMinutes", unit: "분", min: 1, max: 30},
}

// CheckError lists every problem found in a fee rule file, each naming the
// field and the reason, so the operator fixes them in one go. The messages
// are shown on the admin screen (step 8).
type CheckError struct {
	Problems []string
}

func (e *CheckError) Error() string {
	return strings.Join(e.Problems, "; ")
}

// Parse reads and checks the content of a fee rule file. A *CheckError
// lists every problem; a set is returned only when there is none.
func Parse(content []byte) (Set, error) {
	content = bytes.TrimPrefix(content, []byte("\xef\xbb\xbf")) // a UTF-8 BOM some editors write
	var p problems
	switch {
	case len(content) > MaxFileBytes:
		p.add("파일이 너무 큽니다 (%d바이트, 최대 %d바이트)", len(content), MaxFileBytes)
	case len(bytes.TrimSpace(content)) == 0:
		p.add("파일이 비어 있습니다")
	case !json.Valid(content):
		p.add("%s", syntaxProblem(content))
	}
	if len(p) > 0 {
		return Set{}, p.err()
	}

	members, ok := object(content)
	if !ok {
		p.add(`맨 바깥은 기기 종류별 { } 객체여야 합니다 (예: {"bike": {...}})`)
		return Set{}, p.err()
	}
	var set Set
	seen := map[string]bool{}
	for _, m := range members {
		if seen[m.key] {
			p.add("%s: 두 번 적혀 있습니다", m.key)
			continue
		}
		seen[m.key] = true
		switch m.key {
		case KindBike:
			set.Bike = parseRule(m.key, m.raw, &p)
		default:
			p.add("%s: 알 수 없는 기기 종류입니다 (쓸 수 있는 것: %s)", m.key, strings.Join(kinds, ", "))
		}
	}
	if !seen[KindBike] {
		p.add("%s: 필수 항목이 없습니다", KindBike)
	}
	if len(p) > 0 {
		return Set{}, p.err()
	}
	return set, nil
}

// parseRule reads one device kind's rule, adding its problems to p.
func parseRule(kind string, raw json.RawMessage, p *problems) Rule {
	members, ok := object(raw)
	if !ok {
		p.add("%s: { } 객체여야 합니다 (지금 %s)", kind, short(raw))
		return Rule{}
	}
	names := make([]string, len(fields))
	known := map[string]bool{}
	for i, f := range fields {
		names[i] = f.name
		known[f.name] = true
	}
	values := map[string]int64{}
	seen := map[string]bool{}
	for _, m := range members {
		path := kind + "." + m.key
		switch {
		case !known[m.key]:
			p.add("%s: 알 수 없는 항목입니다 (쓸 수 있는 것: %s)", path, strings.Join(names, ", "))
		case seen[m.key]:
			p.add("%s: 두 번 적혀 있습니다", path)
		default:
			seen[m.key] = true
			if v, ok := integer(path, m.raw, p); ok {
				values[m.key] = v
			}
		}
	}
	for _, f := range fields {
		path := kind + "." + f.name
		if !seen[f.name] {
			p.add("%s: 필수 항목이 없습니다", path)
			continue
		}
		v, ok := values[f.name]
		if !ok {
			continue // not a whole number: already reported
		}
		low, lowName := f.min, fmt.Sprintf("%s%s", comma(f.min), f.unit)
		if f.name == "maxKrw" {
			if base, ok := values["baseKrw"]; ok {
				low, lowName = base, fmt.Sprintf("baseKrw(%s원)", comma(base))
			}
		}
		if v < low || v > f.max {
			p.add("%s: %s 이상 %s%s 이하여야 합니다 (지금 %d)", path, lowName, comma(f.max), f.unit, v)
			delete(values, f.name)
			continue
		}
		if f.tens && v%10 != 0 {
			p.add("%s: 10원 단위여야 합니다 (지금 %d)", path, v)
			delete(values, f.name)
		}
	}
	if len(values) != len(fields) {
		return Rule{}
	}
	return fileRule{
		BaseMinutes: values["baseMinutes"], BaseKRW: values["baseKrw"],
		UnitMinutes: values["unitMinutes"], UnitKRW: values["unitKrw"],
		MaxKRW:      values["maxKrw"],
		HoldMinutes: values["holdMinutes"],
	}.rule()
}

// integer reads a whole number written as a JSON number (not a string).
func integer(path string, raw json.RawMessage, p *problems) (int64, bool) {
	s := string(raw)
	v, err := strconv.ParseInt(s, 10, 64)
	switch {
	case err == nil:
		return v, true
	case strings.HasPrefix(s, `"`):
		p.add("%s: 따옴표 없는 숫자여야 합니다 (지금 %s)", path, short(raw))
	case errors.Is(err, strconv.ErrRange):
		p.add("%s: 너무 큰 수입니다 (지금 %s)", path, short(raw))
	case s != "" && (s[0] == '-' || (s[0] >= '0' && s[0] <= '9')):
		p.add("%s: 정수여야 합니다 (지금 %s)", path, short(raw))
	default:
		p.add("%s: 숫자여야 합니다 (지금 %s)", path, short(raw))
	}
	return 0, false
}

// member is one key of a JSON object with its raw value.
type member struct {
	key string
	raw json.RawMessage
}

// object reads a valid JSON value as an object's members in order, keeping
// keys written twice (a map would hide them). ok is false for a non-object.
func object(raw []byte) ([]member, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	var out []member
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, false
		}
		key, _ := t.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, false
		}
		out = append(out, member{key: key, raw: v})
	}
	return out, true
}

// syntaxProblem describes invalid JSON with the line it was found on.
func syntaxProblem(content []byte) string {
	var v any
	err := json.Unmarshal(content, &v)
	var se *json.SyntaxError
	if errors.As(err, &se) {
		line := 1 + bytes.Count(content[:min(int(se.Offset), len(content))], []byte("\n"))
		return fmt.Sprintf("JSON 형식이 아닙니다 (%d번째 줄): %s", line, se.Error())
	}
	return fmt.Sprintf("JSON 형식이 아닙니다: %v", err)
}

// short shows a raw value in a message, cut to a readable length.
func short(raw []byte) string {
	s := string(bytes.TrimSpace(raw))
	if r := []rune(s); len(r) > 40 {
		return string(r[:40]) + "…"
	}
	return s
}

// comma writes n with thousands separators: 50000 → "50,000".
// Won words an amount for people, e.g. 20,000원 (the operator's alerts and mismatches).
func Won(krw int64) string { return comma(krw) + "원" }

func comma(n int64) string {
	s := strconv.FormatInt(n, 10)
	if n < 0 || len(s) <= 3 {
		return s
	}
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return b.String()
}

type problems []string

func (p *problems) add(format string, args ...any) {
	*p = append(*p, fmt.Sprintf(format, args...))
}

func (p problems) err() error {
	return &CheckError{Problems: p}
}
