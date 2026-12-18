import type { components } from "./api/schema";

// 관리자 API가 주고받는 모양 (api/admin.yaml). 로그인과 자전거의 것은 api/client.ts 에 있다.
type Schemas = components["schemas"];

export type Attention = Schemas["Attention"];
export type FaultKind = Schemas["FaultKind"];
export type FaultReport = Schemas["AdminFaultReport"];
export type Fault = Schemas["AdminFault"];
export type FaultList = Schemas["AdminFaultList"];
export type RentalState = Schemas["RentalState"];
export type Rental = Schemas["AdminRental"];
export type RentalDetail = Schemas["AdminRentalDetail"];
export type RentalList = Schemas["AdminRentalList"];
export type RentalSearch = Schemas["RentalSearch"];
export type LedgerEntry = Schemas["LedgerEntry"];
export type Person = Schemas["AdminPerson"];
export type EndRideRequest = Schemas["EndRideRequest"];
export type UnpaidList = Schemas["UnpaidList"];
export type Mismatch = Schemas["Mismatch"];
export type MismatchList = Schemas["MismatchList"];
export type Alert = Schemas["Alert"];
export type AlertList = Schemas["AlertList"];
export type FeeRuleVersion = Schemas["FeeRuleVersion"];
export type FeeRules = Schemas["FeeRules"];
export type AuditCategory = Schemas["AuditCategory"];
export type AuditEntry = Schemas["AuditEntry"];
export type AuditList = Schemas["AuditList"];
