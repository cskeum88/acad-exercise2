import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";

// 개발 중에는 Vite 화면 서버가 /api 와 /hooks 를 Go 서버로 넘긴다.
// 배포 때는 빌드 결과(dist)가 Go 실행 파일에 들어간다 (ADR-011).
export default defineConfig({
  plugins: [react()],
  server: {
    proxy: {
      "/api": "http://127.0.0.1:8080",
      "/hooks": "http://127.0.0.1:8080",
    },
  },
  build: { outDir: "dist", emptyOutDir: true },
  test: {
    include: ["src/**/*.test.ts"],
    coverage: {
      provider: "v8",
      include: ["src/**/*.ts"],
      exclude: ["src/api/schema.d.ts", "src/admin/api/schema.d.ts", "src/**/*.test.ts", "src/main.tsx"],
    },
  },
});
