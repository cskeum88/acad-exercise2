package feerule

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// bikeFile builds a fee rule file from today's values, with some raw JSON
// values replaced and some fields left out.
func bikeFile(over map[string]string, drop ...string) string {
	values := map[string]string{
		"baseMinutes": "30", "baseKrw": "1000", "unitMinutes": "10", "unitKrw": "300", "maxKrw": "20000", "holdMinutes": "5",
	}
	for k, v := range over {
		values[k] = v
	}
	var parts []string
	for _, f := range append([]string{"baseMinutes", "baseKrw", "unitMinutes", "unitKrw", "maxKrw", "holdMinutes"}, extraKeys(over)...) {
		if slices.Contains(drop, f) {
			continue
		}
		parts = append(parts, `"`+f+`": `+values[f])
	}
	return `{"bike": {` + strings.Join(parts, ", ") + `}}`
}

// extraKeys are the keys of over that are not fields (unknown fields under test).
func extraKeys(over map[string]string) []string {
	var out []string
	for k := range over {
		if !slices.ContainsFunc(fields, func(f field) bool { return f.name == k }) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func problemsOf(t *testing.T, content string) []string {
	t.Helper()
	set, err := Parse([]byte(content))
	var ce *CheckError
	if !errors.As(err, &ce) {
		t.Fatalf("Parse(%s) = %+v, %v; want a *CheckError", content, set, err)
	}
	if set != (Set{}) {
		t.Fatalf("Parse(%s) returned a set with its error: %+v", content, set)
	}
	if ce.Error() != strings.Join(ce.Problems, "; ") {
		t.Fatalf("Error() = %q", ce.Error())
	}
	return ce.Problems
}

// The shipped config/fee-rules.json is version 1: today's values.
func TestShippedFileIsTheDefault(t *testing.T) {
	b, err := os.ReadFile("../../../config/fee-rules.json")
	if err != nil {
		t.Fatal(err)
	}
	set, err := Parse(b)
	if err != nil || set != (Set{Bike: Default()}) {
		t.Fatalf("shipped file: %+v, %v; want %+v", set, err, Default())
	}
}

// 상한·하한 (R014): 경계 바로 안쪽은 통과하고 바로 바깥쪽은 어느 항목이 왜 틀렸는지 알려 준다.
func TestParseBounds(t *testing.T) {
	cases := []struct {
		over map[string]string
		want string // "" passes
	}{
		{map[string]string{"baseMinutes": "1"}, ""},
		{map[string]string{"baseMinutes": "240"}, ""},
		{map[string]string{"baseMinutes": "0"}, "bike.baseMinutes: 1분 이상 240분 이하여야 합니다 (지금 0)"},
		{map[string]string{"baseMinutes": "241"}, "bike.baseMinutes: 1분 이상 240분 이하여야 합니다 (지금 241)"},
		{map[string]string{"baseMinutes": "-30"}, "bike.baseMinutes: 1분 이상 240분 이하여야 합니다 (지금 -30)"},

		{map[string]string{"baseKrw": "100", "maxKrw": "100"}, ""},
		{map[string]string{"baseKrw": "50000", "maxKrw": "50000"}, ""},
		{map[string]string{"baseKrw": "90"}, "bike.baseKrw: 100원 이상 50,000원 이하여야 합니다 (지금 90)"},
		{map[string]string{"baseKrw": "50010", "maxKrw": "60000"}, "bike.baseKrw: 100원 이상 50,000원 이하여야 합니다 (지금 50010)"},
		{map[string]string{"baseKrw": "1005"}, "bike.baseKrw: 10원 단위여야 합니다 (지금 1005)"},

		{map[string]string{"unitMinutes": "1"}, ""},
		{map[string]string{"unitMinutes": "120"}, ""},
		{map[string]string{"unitMinutes": "0"}, "bike.unitMinutes: 1분 이상 120분 이하여야 합니다 (지금 0)"},
		{map[string]string{"unitMinutes": "121"}, "bike.unitMinutes: 1분 이상 120분 이하여야 합니다 (지금 121)"},

		{map[string]string{"unitKrw": "0"}, ""},
		{map[string]string{"unitKrw": "50000"}, ""},
		{map[string]string{"unitKrw": "-10"}, "bike.unitKrw: 0원 이상 50,000원 이하여야 합니다 (지금 -10)"},
		{map[string]string{"unitKrw": "50010"}, "bike.unitKrw: 0원 이상 50,000원 이하여야 합니다 (지금 50010)"},
		{map[string]string{"unitKrw": "305"}, "bike.unitKrw: 10원 단위여야 합니다 (지금 305)"},

		{map[string]string{"maxKrw": "1000"}, ""}, // = baseKrw
		{map[string]string{"maxKrw": "200000"}, ""},
		{map[string]string{"maxKrw": "990"}, "bike.maxKrw: baseKrw(1,000원) 이상 200,000원 이하여야 합니다 (지금 990)"},
		{map[string]string{"maxKrw": "200010"}, "bike.maxKrw: baseKrw(1,000원) 이상 200,000원 이하여야 합니다 (지금 200010)"},
		{map[string]string{"maxKrw": "20005"}, "bike.maxKrw: 10원 단위여야 합니다 (지금 20005)"},

		{map[string]string{"holdMinutes": "1"}, ""},
		{map[string]string{"holdMinutes": "30"}, ""},
		{map[string]string{"holdMinutes": "0"}, "bike.holdMinutes: 1분 이상 30분 이하여야 합니다 (지금 0)"},
		{map[string]string{"holdMinutes": "31"}, "bike.holdMinutes: 1분 이상 30분 이하여야 합니다 (지금 31)"},
	}
	for _, c := range cases {
		content := bikeFile(c.over)
		if c.want == "" {
			set, err := Parse([]byte(content))
			if err != nil {
				t.Errorf("Parse(%s): %v", content, err)
				continue
			}
			for k, v := range c.over {
				if got := valueOf(set.Bike, k); got != v {
					t.Errorf("Parse(%s): %s = %s, want %s", content, k, got, v)
				}
			}
			continue
		}
		if got := problemsOf(t, content); !slices.Equal(got, []string{c.want}) {
			t.Errorf("Parse(%s):\n got %q\nwant %q", content, got, c.want)
		}
	}
}

// valueOf reads a field of a rule back in the file's unit.
func valueOf(r Rule, name string) string {
	f := r.file()
	n := map[string]int64{
		"baseMinutes": f.BaseMinutes, "baseKrw": f.BaseKRW, "unitMinutes": f.UnitMinutes,
		"unitKrw": f.UnitKRW, "maxKrw": f.MaxKRW, "holdMinutes": f.HoldMinutes,
	}[name]
	return strconv.FormatInt(n, 10)
}

// The file's shape: strict JSON, every field a whole number, nothing unknown.
func TestParseShape(t *testing.T) {
	ok := bikeFile(nil)
	cases := []struct {
		name, content string
		want          []string // every problem, in order
	}{
		{"empty file", "", []string{"파일이 비어 있습니다"}},
		{"only spaces", " \n\t ", []string{"파일이 비어 있습니다"}},
		{"too large", strings.Repeat(" ", MaxFileBytes) + ok, []string{fmt.Sprintf("파일이 너무 큽니다 (%d바이트, 최대 65536바이트)", MaxFileBytes+len(ok))}},
		{"not JSON", `{"bike": {"baseKrw": 1000,}}`, []string{"JSON 형식이 아닙니다 (1번째 줄): invalid character '}' looking for beginning of object key string"}},
		{"not JSON on line 3", "{\n  \"bike\": {\n    \"baseKrw\" 1000\n  }\n}", []string{"JSON 형식이 아닙니다 (3번째 줄): invalid character '1' after object key"}},
		{"cut short", `{"bike": {`, []string{"JSON 형식이 아닙니다 (1번째 줄): unexpected end of JSON input"}},
		{"two objects", ok + ok, []string{"JSON 형식이 아닙니다 (1번째 줄): invalid character '{' after top-level value"}},
		{"top level array", `[` + ok + `]`, []string{`맨 바깥은 기기 종류별 { } 객체여야 합니다 (예: {"bike": {...}})`}},
		{"top level string", `"bike"`, []string{`맨 바깥은 기기 종류별 { } 객체여야 합니다 (예: {"bike": {...}})`}},
		{"no bike", `{}`, []string{"bike: 필수 항목이 없습니다"}},
		{"bike not an object", `{"bike": 3}`, []string{"bike: { } 객체여야 합니다 (지금 3)"}},
		{"bike an array", `{"bike": [30, 1000]}`, []string{"bike: { } 객체여야 합니다 (지금 [30, 1000])"}},
		{"unknown kind", `{"scooter": {}, ` + ok[1:], []string{"scooter: 알 수 없는 기기 종류입니다 (쓸 수 있는 것: bike)"}},
		{"kind in capitals", `{"Bike": ` + bikeFile(nil)[9:], []string{"Bike: 알 수 없는 기기 종류입니다 (쓸 수 있는 것: bike)", "bike: 필수 항목이 없습니다"}},
		{"bike twice", strings.TrimSuffix(ok, "}") + `, "bike": {}}`, []string{"bike: 두 번 적혀 있습니다"}},
		{"field twice", bikeFile(map[string]string{"baseKrw": `1000, "baseKrw": 1500`}), []string{"bike.baseKrw: 두 번 적혀 있습니다"}},
		{"missing field", bikeFile(nil, "holdMinutes"), []string{"bike.holdMinutes: 필수 항목이 없습니다"}},
		{"all fields missing", `{"bike": {}}`, []string{
			"bike.baseMinutes: 필수 항목이 없습니다", "bike.baseKrw: 필수 항목이 없습니다", "bike.unitMinutes: 필수 항목이 없습니다",
			"bike.unitKrw: 필수 항목이 없습니다", "bike.maxKrw: 필수 항목이 없습니다", "bike.holdMinutes: 필수 항목이 없습니다",
		}},
		{"unknown field", bikeFile(map[string]string{"baseFee": "1000"}), []string{
			"bike.baseFee: 알 수 없는 항목입니다 (쓸 수 있는 것: baseMinutes, baseKrw, unitMinutes, unitKrw, maxKrw, holdMinutes)",
		}},
		{"decimal", bikeFile(map[string]string{"baseKrw": "1000.5"}), []string{"bike.baseKrw: 정수여야 합니다 (지금 1000.5)"}},
		{"decimal zero", bikeFile(map[string]string{"baseMinutes": "30.0"}), []string{"bike.baseMinutes: 정수여야 합니다 (지금 30.0)"}},
		{"exponent", bikeFile(map[string]string{"baseKrw": "1e3"}), []string{"bike.baseKrw: 정수여야 합니다 (지금 1e3)"}},
		{"negative decimal", bikeFile(map[string]string{"unitKrw": "-0.5"}), []string{"bike.unitKrw: 정수여야 합니다 (지금 -0.5)"}},
		{"quoted number", bikeFile(map[string]string{"baseKrw": `"1000"`}), []string{`bike.baseKrw: 따옴표 없는 숫자여야 합니다 (지금 "1000")`}},
		{"null", bikeFile(map[string]string{"maxKrw": "null"}), []string{"bike.maxKrw: 숫자여야 합니다 (지금 null)"}},
		{"bool", bikeFile(map[string]string{"holdMinutes": "true"}), []string{"bike.holdMinutes: 숫자여야 합니다 (지금 true)"}},
		{"array", bikeFile(map[string]string{"unitMinutes": "[10]"}), []string{"bike.unitMinutes: 숫자여야 합니다 (지금 [10])"}},
		{"huge number", bikeFile(map[string]string{"maxKrw": "99999999999999999999"}), []string{"bike.maxKrw: 너무 큰 수입니다 (지금 99999999999999999999)"}},
		{"long value cut", bikeFile(map[string]string{"baseKrw": `"` + strings.Repeat("가", 50) + `"`}), []string{
			`bike.baseKrw: 따옴표 없는 숫자여야 합니다 (지금 "` + strings.Repeat("가", 39) + `…)`,
		}},
		{"every problem at once", bikeFile(map[string]string{"baseKrw": "0", "maxKrw": "50", "holdMinutes": "99", "note": `"x"`}), []string{
			"bike.note: 알 수 없는 항목입니다 (쓸 수 있는 것: baseMinutes, baseKrw, unitMinutes, unitKrw, maxKrw, holdMinutes)",
			"bike.baseKrw: 100원 이상 50,000원 이하여야 합니다 (지금 0)",
			"bike.maxKrw: 100원 이상 200,000원 이하여야 합니다 (지금 50)", // baseKrw is wrong, so the general lower bound
			"bike.holdMinutes: 1분 이상 30분 이하여야 합니다 (지금 99)",
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := problemsOf(t, c.content); !slices.Equal(got, c.want) {
				t.Errorf("Parse(%.80s):\n got %q\nwant %q", c.content, got, c.want)
			}
		})
	}
}

// Formatting, key order and a UTF-8 BOM (Windows editors) do not matter.
func TestParseAcceptsAnyLayout(t *testing.T) {
	for _, content := range []string{
		"\n\n{\"bike\":{\"holdMinutes\":5,\"maxKrw\":20000,\"unitKrw\":300,\"unitMinutes\":10,\"baseKrw\":1000,\"baseMinutes\":30}}\n",
		"\xef\xbb\xbf" + bikeFile(nil),
		bikeFile(map[string]string{"baseKrw": "1000 ", "maxKrw": "\n20000\n"}),
	} {
		set, err := Parse([]byte(content))
		if err != nil || set != (Set{Bike: Default()}) {
			t.Errorf("Parse(%q) = %+v, %v", content, set, err)
		}
	}
}

func TestComma(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 100: "100", 999: "999", 1000: "1,000", 50000: "50,000", 200000: "200,000", 1234567: "1,234,567", -1000: "-1000"} {
		if got := comma(n); got != want {
			t.Errorf("comma(%d) = %q, want %q", n, got, want)
		}
	}
}
