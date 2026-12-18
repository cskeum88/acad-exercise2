// 화면 코드 규칙 검사 (ESLint). `npm run lint`, `make lint`, ACAD run_checks 의 lint 항목이 부른다.
// 타입 정보를 쓰는 규칙(recommendedTypeChecked)으로 기다리지 않은 Promise 같은 실수까지 잡는다.
import js from "@eslint/js";
import reactHooks from "eslint-plugin-react-hooks";
import globals from "globals";
import tseslint from "typescript-eslint";

export default tseslint.config(
  {
    // 빌드 결과, 시험 결과, 자동 생성 코드는 검사하지 않는다
    ignores: [
      "dist/**",
      "dist-admin/**",
      "coverage/**",
      "test-results/**",
      "playwright-report/**",
      "src/api/schema.d.ts",
      "src/admin/api/schema.d.ts",
    ],
  },
  js.configs.recommended,
  ...tseslint.configs.recommendedTypeChecked,
  {
    languageOptions: {
      parserOptions: {
        projectService: {
          // eslint.config.js 와 playwright.config.ts 는 가장 가까운 tsconfig.json 에 들어 있지 않아
          // 기본 프로젝트로 읽는다 (playwright.config.ts 의 타입 검사는 e2e/tsconfig.json 이 한다)
          allowDefaultProject: ["*.config.js", "playwright.config.ts"],
        },
        tsconfigRootDir: import.meta.dirname,
      },
    },
  },
  {
    files: ["src/**/*.{ts,tsx}", "admin/**/*.{ts,tsx}"],
    languageOptions: { globals: globals.browser },
    ...reactHooks.configs.flat["recommended-latest"],
  },
  {
    files: ["e2e/**/*.ts", "scripts/**/*.mjs", "*.config.{js,ts}"],
    languageOptions: { globals: globals.node },
  },
  {
    rules: {
      // 쓰지 않는 변수는 오류. 일부러 버리는 값은 _ 로 시작한다
      "@typescript-eslint/no-unused-vars": ["error", { argsIgnorePattern: "^_", varsIgnorePattern: "^_" }],
      // onClick={async () => ...} 처럼 JSX 속성에 비동기 함수를 주는 것은 React 에서 흔한 방식이라 허용한다.
      // setInterval 같은 곳에 Promise 를 버리는 것은 계속 잡는다.
      "@typescript-eslint/no-misused-promises": ["error", { checksVoidReturn: { attributes: false } }],
    },
  },
  {
    files: ["src/**/*.{ts,tsx}"],
    rules: {
      // 화면은 서버 상태를 몇 초마다 다시 받아(폴링) 화면에 넣는다. 이것은 React 문서가 허용하는
      // "바깥 시스템을 구독하고 그 콜백에서 setState" 경우인데, 규칙이 await 뒤의 setState 를
      // 동기 호출로 잘못 본다. 데이터 조회 라이브러리를 들이기 전까지 끈다.
      "react-hooks/set-state-in-effect": "off",
    },
  },
  {
    // 타입 정보가 없는 JS 설정 파일과 스크립트에는 타입 규칙을 걸지 않는다
    files: ["*.config.js", "scripts/**/*.mjs"],
    ...tseslint.configs.disableTypeChecked,
  },
);
