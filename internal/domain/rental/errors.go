package rental

import (
	"errors"
	"time"
)

// Error is a rejection the user can see. Code goes to the API as-is.
type Error struct {
	Code    string
	Message string
	RetryAt *time.Time // RESERVE_COOLDOWN: when the person may reserve the bike again
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Is matches rejections by code, so errors.Is(err, ErrReserveCooldown) holds
// for a cooldown rejection that carries its own RetryAt.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == e.Code
}

// Rejections. The entry layer maps codes to HTTP statuses.
var (
	ErrBikeNotFound       = &Error{Code: "BIKE_NOT_FOUND", Message: "자전거를 찾을 수 없습니다"}
	ErrBikeUnavailable    = &Error{Code: "BIKE_UNAVAILABLE", Message: "이용이 중지된 자전거입니다"}
	ErrBikeTaken          = &Error{Code: "BIKE_TAKEN", Message: "다른 사람이 먼저 예약했습니다"}
	ErrAlreadyRenting     = &Error{Code: "ALREADY_RENTING", Message: "이미 진행 중인 이용 건이 있습니다"}
	ErrConsentRequired    = &Error{Code: "CONSENT_REQUIRED", Message: "이용약관과 개인정보 수집·이용에 동의하면 예약할 수 있습니다"}
	ErrUnpaidFare         = &Error{Code: "UNPAID_FARE", Message: "내지 않은 추가 요금이 있습니다. 추가 요금을 내면 다시 예약할 수 있습니다"}
	ErrOutsideHours       = &Error{Code: "OUTSIDE_HOURS", Message: "예약은 공휴일을 뺀 평일 08시부터 22시까지 받습니다"}
	ErrReservationsPaused = &Error{Code: "RESERVATIONS_PAUSED", Message: "자전거 회사나 카드 결제와 연결되지 않아 새 예약을 잠시 받지 않습니다"}
	ErrReserveCooldown    = &Error{Code: "RESERVE_COOLDOWN", Message: "취소·만료한 자전거는 5분 뒤에 다시 예약할 수 있습니다"}
	ErrRentalNotFound     = &Error{Code: "RENTAL_NOT_FOUND", Message: "이용 건을 찾을 수 없습니다"}
	ErrInvalidState       = &Error{Code: "INVALID_STATE", Message: "지금 상태에서는 할 수 없는 요청입니다"}
	ErrPaymentDeadline    = &Error{Code: "PAYMENT_DEADLINE_PASSED", Message: "결제 시간 3분이 지났습니다"}
	ErrPaymentDeclined    = &Error{Code: "PAYMENT_DECLINED", Message: "결제가 승인되지 않았습니다"}
	ErrPaymentUnavailable = &Error{Code: "PAYMENT_UNAVAILABLE", Message: "결제를 준비하지 못했습니다. 잠시 후 다시 시도해 주세요"}
	ErrPaymentInProgress  = &Error{Code: "PAYMENT_IN_PROGRESS", Message: "카드 승인 결과를 기다리는 중입니다. 잠시 뒤 다시 시도해 주세요"}
	ErrReservationExpired = &Error{Code: "RESERVATION_EXPIRED", Message: "예약 시간 5분이 지났습니다"}
	ErrWrongBike          = &Error{Code: "WRONG_BIKE", Message: "예약한 자전거의 QR이 아닙니다"}
	ErrNoExtraFare        = &Error{Code: "NO_EXTRA_FARE", Message: "낼 추가 요금이 없습니다"}
	ErrFaultNotFound      = &Error{Code: "FAULT_NOT_FOUND", Message: "고장 신고를 찾을 수 없습니다"}
	ErrFaultResolved      = &Error{Code: "FAULT_RESOLVED", Message: "이미 처리한 신고입니다"}
	ErrNotRefundable      = &Error{Code: "NOT_REFUNDABLE", Message: "이미 결제를 취소했거나 적립금으로 돌려준 이용 건입니다"}
	ErrFaultReportClosed  = &Error{Code: "FAULT_REPORT_CLOSED", Message: "이용이 끝나고 24시간이 지나 신고할 수 없습니다"}
)

// cooldown is ErrReserveCooldown with the time the bike may be reserved again.
func cooldown(retryAt time.Time) error {
	e := *ErrReserveCooldown
	e.RetryAt = &retryAt
	return &e
}

// AsError extracts a rental rejection from err.
func AsError(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}
