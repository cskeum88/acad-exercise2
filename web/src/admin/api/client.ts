import createClient from "openapi-fetch";
import type { components, paths } from "./schema";

// 관리자 API (api/admin.yaml). 관리자 리스너에서만 열린다.
export type Admin = components["schemas"]["Admin"];
export type AdminBike = components["schemas"]["AdminBike"];
export type AdminBikeList = components["schemas"]["AdminBikeList"];
export type BikeStatus = AdminBike["status"];
export type OtpSetup = components["schemas"]["OtpSetup"];
export type ApiError = components["schemas"]["Error"];

// 관리자 세션 쿠키(cm_admin, Path=/admin/, SameSite=Strict)는 브라우저가 같은 출처 요청에 붙인다.
export function makeAdminClient() {
  return createClient<paths>({ baseUrl: window.location.origin, credentials: "same-origin" });
}

export type AdminClient = ReturnType<typeof makeAdminClient>;
