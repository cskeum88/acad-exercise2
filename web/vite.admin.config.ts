import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// 관리자 화면 빌드 (npm run build 가 이용자 화면 다음에 부른다).
// 결과(dist-admin)는 Go 실행 파일에 들어가 관리자 리스너에서만 나간다 (web/embed.go AdminFiles).
// 경로는 web/ 에서 본 상대 경로다 (npm 스크립트는 web/ 에서 돈다).
export default defineConfig({
  root: "admin",
  // 관리자 리스너가 화면을 / 에 두든 /admin/ 에 두든 그대로 열리도록 상대 경로로 묶는다.
  base: "./",
  plugins: [react()],
  // 개발 중(npm run dev:admin)에는 관리자 API를 관리자 리스너로 넘긴다. 쿠키 경로(/admin/)가 그대로 맞는다.
  server: {
    port: 5174,
    strictPort: true,
    proxy: { "/admin/api": "http://127.0.0.1:8081" },
  },
  build: { outDir: "../dist-admin", emptyOutDir: true },
});
