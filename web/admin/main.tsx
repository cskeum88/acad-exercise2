// 관리자 화면의 시작점. 관리자 빌드(vite.admin.config.ts)는 web/admin 을 뿌리로 삼으므로 시작점도 여기에 둔다.
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { AdminApp } from "../src/admin/AdminApp";
import "../src/style.css";
import "../src/admin/admin.css";

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <AdminApp />
  </StrictMode>,
);
