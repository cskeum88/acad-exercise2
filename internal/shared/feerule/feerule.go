// Package feerule is 요금 규칙 읽기 (architecture.md 5.2 공통 기반): it reads
// the fee rule file, checks it and applies only a rule that passes
// (AD-M003, ADR-004), and computes fares from a rule (arch-story.md 요금 규칙).
//
// 30분 요금을 먼저 내고, 30분을 넘으면 10분마다 추가 요금을 붙인다. 10분이
// 안 돼도 10분으로 올려 계산하고, 이용 건마다 최대 요금을 둔다.
//
// The pieces:
//   - Parse checks the content of the file (check.go): strict JSON, every
//     amount and time between an upper and a lower bound (R014).
//   - Watcher reads the file every 2 seconds and stores a rule that passes as
//     a new version in fee_rule_versions, the change history (watcher.go). A
//     rule that fails is not applied; the latest version stays.
//   - Book reads the stored versions (book.go). A rental is pinned to the
//     version that was current when it was created (AD-F003); the billing
//     module looks the rule up by that number.
package feerule

import (
	"encoding/json"
	"fmt"
	"time"
)

// Rule is the fee rule of one device kind. Amounts are whole won.
type Rule struct {
	Base    time.Duration // 선결제로 탈 수 있는 시간 (30분)
	BaseKRW int64         // 선결제 금액
	Unit    time.Duration // 추가 요금 단위 (10분)
	UnitKRW int64         // 단위당 추가 요금
	MaxKRW  int64         // 이용 건마다 최대 요금
	Hold    time.Duration // 결제한 뒤 예약 유지 시간 (5분)
}

// Set is the content of the fee rule file: one rule per device kind. The
// MVP rents bikes only, so a set has exactly the bike rule.
type Set struct {
	Bike Rule
}

// Version is a set that was applied, with its version number.
type Version struct {
	Number    int64
	Set                 // the rules of this version
	AppliedAt time.Time // when it was applied (version 1: when the database was set up)
}

// Default is the rule of version 1 and of config/fee-rules.json as shipped:
// the values used since the Walking Skeleton.
func Default() Rule {
	return Rule{
		Base: 30 * time.Minute, BaseKRW: 1000,
		Unit: 10 * time.Minute, UnitKRW: 300,
		MaxKRW: 20000,
		Hold:   5 * time.Minute,
	}
}

// Fare returns the fare for a ride of length d.
func (r Rule) Fare(d time.Duration) int64 {
	if d <= r.Base {
		return r.BaseKRW
	}
	over := d - r.Base
	units := int64((over + r.Unit - 1) / r.Unit)
	return min(r.BaseKRW+units*r.UnitKRW, r.MaxKRW)
}

// Minutes rounds a ride up to whole minutes for display.
func Minutes(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	return int((d + time.Minute - 1) / time.Minute)
}

// fileRule is one device kind as written in the file and stored in
// fee_rule_versions.rule: times in whole minutes, amounts in whole won.
type fileRule struct {
	BaseMinutes int64 `json:"baseMinutes"`
	BaseKRW     int64 `json:"baseKrw"`
	UnitMinutes int64 `json:"unitMinutes"`
	UnitKRW     int64 `json:"unitKrw"`
	MaxKRW      int64 `json:"maxKrw"`
	HoldMinutes int64 `json:"holdMinutes"`
}

type fileSet struct {
	Bike *fileRule `json:"bike"`
}

func (r Rule) file() *fileRule {
	return &fileRule{
		BaseMinutes: int64(r.Base / time.Minute), BaseKRW: r.BaseKRW,
		UnitMinutes: int64(r.Unit / time.Minute), UnitKRW: r.UnitKRW,
		MaxKRW:      r.MaxKRW,
		HoldMinutes: int64(r.Hold / time.Minute),
	}
}

func (f fileRule) rule() Rule {
	return Rule{
		Base: time.Duration(f.BaseMinutes) * time.Minute, BaseKRW: f.BaseKRW,
		Unit: time.Duration(f.UnitMinutes) * time.Minute, UnitKRW: f.UnitKRW,
		MaxKRW: f.MaxKRW,
		Hold:   time.Duration(f.HoldMinutes) * time.Minute,
	}
}

// MarshalJSON writes the set in the file's shape, as stored in fee_rule_versions.rule.
func (s Set) MarshalJSON() ([]byte, error) {
	return json.Marshal(fileSet{Bike: s.Bike.file()})
}

// decodeStored reads a stored version's rule. It does not apply today's
// bounds: a version passed the checks of its day, and rentals pinned to it
// keep it even if the bounds change later. It only refuses a rule the fare
// cannot be computed with.
func decodeStored(b []byte) (Set, error) {
	var f fileSet
	if err := json.Unmarshal(b, &f); err != nil {
		return Set{}, fmt.Errorf("stored fee rule: %w", err)
	}
	if f.Bike == nil || f.Bike.BaseMinutes <= 0 || f.Bike.UnitMinutes <= 0 || f.Bike.HoldMinutes <= 0 {
		return Set{}, fmt.Errorf("stored fee rule has no usable bike rule: %s", b)
	}
	return Set{Bike: f.Bike.rule()}, nil
}
