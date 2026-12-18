import { useCallback, useEffect, useMemo, useState } from "react";
import { IDLE_LOGOUT_TEXT, errorText } from "./admin";
import { NETWORK_TEXT } from "./answer";
import { makeAdminClient, type Admin, type OtpSetup } from "./api/client";
import { Enroll, Login, note, type Note } from "./Login";
import { tabHref } from "./route";
import { Shell } from "./Shell";

type Phase =
  | { kind: "checking" }
  | { kind: "login"; notice?: Note; adminId?: string }
  | { kind: "enroll"; setup: OtpSetup; adminId: string }
  | { kind: "main"; admin: Admin };

export function AdminApp() {
  const client = useMemo(() => makeAdminClient(), []);
  const [phase, setPhase] = useState<Phase>({ kind: "checking" });

  useEffect(() => {
    client
      .GET("/admin/api/v1/me", { params: {} })
      .then(({ data, error }) => {
        if (data) setPhase({ kind: "main", admin: data });
        else setPhase({ kind: "login", notice: error?.code === "FORBIDDEN" ? note(errorText("FORBIDDEN")) : undefined });
      })
      .catch(() => setPhase({ kind: "login", notice: note(NETWORK_TEXT) }));
  }, [client]);

  // 보던 탭은 주소에 남는다: 다시 로그인하면 하던 일을 이어 간다.
  const expired = useCallback(() => setPhase({ kind: "login", notice: note(IDLE_LOGOUT_TEXT) }), []);

  // 스스로 로그아웃하면 다음 사람은 첫 화면(자전거)에서 시작한다.
  const logout = useCallback(async () => {
    await client.POST("/admin/api/v1/logout", { params: {} }).catch(() => undefined);
    window.history.replaceState(null, "", tabHref("bikes"));
    setPhase({ kind: "login", notice: note("로그아웃했어요.", false) });
  }, [client]);

  switch (phase.kind) {
    case "checking":
      return <main className="admin-auth" aria-busy="true" />;
    case "login":
      return (
        <Login
          client={client}
          notice={phase.notice}
          adminId={phase.adminId}
          onLoggedIn={(admin) => setPhase({ kind: "main", admin })}
          onEnroll={(setup, adminId) => setPhase({ kind: "enroll", setup, adminId })}
        />
      );
    case "enroll":
      return (
        <Enroll
          client={client}
          setup={phase.setup}
          onDone={(admin) => setPhase({ kind: "main", admin })}
          onRestart={(notice) => setPhase({ kind: "login", notice, adminId: phase.adminId })}
        />
      );
    case "main":
      return <Shell client={client} admin={phase.admin} onLogout={logout} onExpired={expired} />;
  }
}
