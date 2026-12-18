import { useCallback, useEffect, useState } from "react";
import { ask } from "../api/ask";
import type { Client, LegalDocument } from "../api/client";

// 지금 게시한 약관·개인정보 문서. docs 는 받는 중이면 undefined, 받지 못했으면 null.
export function useLegalDocuments(client: Client) {
  const [docs, setDocs] = useState<LegalDocument[] | null | undefined>(undefined);
  const reload = useCallback(async () => {
    setDocs(undefined);
    const { data } = await ask(client.GET("/api/v1/legal-documents"));
    setDocs(data?.documents ?? null);
  }, [client]);
  useEffect(() => void reload(), [reload]);
  return { docs, reload };
}
