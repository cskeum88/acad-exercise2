import type { LegalDocument, LegalDocumentKind } from "../api/client";

// 약관·개인정보 동의(F16). 누가 언제 동의했는지는 서버만 남긴다. 화면은 저장하지 않는다.

export const DRAFT_TEXT = "아직 법률 검토를 받지 않은 초안이에요. 정식 문서는 내용이 달라질 수 있어요.";
export const DOCUMENT_CHANGED_TEXT = "문서가 새 판으로 바뀌었어요. 바뀐 내용을 확인하고 다시 동의해 주세요.";

// 이 사람이 아직 동의하지 않은 문서 (Me.consentsNeeded). 게시한 순서 그대로.
export function docsToAgree(docs: readonly LegalDocument[], needed: readonly LegalDocumentKind[]): LegalDocument[] {
  return docs.filter((d) => d.consentRequired && needed.includes(d.kind));
}

export type Ticks = ReadonlySet<LegalDocumentKind>;

export const allTicked = (docs: readonly LegalDocument[], ticks: Ticks) => docs.length > 0 && docs.every((d) => ticks.has(d.kind));

export function tick(ticks: Ticks, kind: LegalDocumentKind, on: boolean): Ticks {
  const next = new Set(ticks);
  if (on) next.add(kind);
  else next.delete(kind);
  return next;
}

export const tickAll = (docs: readonly LegalDocument[], on: boolean): Ticks => new Set(on ? docs.map((d) => d.kind) : []);

// 동의 요청에 싣는 것: 화면에서 본 문서의 종류와 판. 그 사이 판이 바뀌었으면 서버가 DOCUMENT_CHANGED 로 거절한다.
export const consentBody = (docs: readonly LegalDocument[]) => ({ documents: docs.map(({ kind, version }) => ({ kind, version })) });
