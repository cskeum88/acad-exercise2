import { createHmac } from "node:crypto";

// 시험에서 휴대폰 인증 앱 대신 6자리를 만든다 (RFC 6238: HMAC-SHA1, 30초, 6자리).
// 서버는 지금 단계 앞뒤 하나(t-1..t+1)까지 받지만, 마지막으로 쓴 단계보다 뒤의 단계만 받는다.

const STEP_MS = 30_000;
const ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";

export const stepAt = (ms = Date.now()) => Math.floor(ms / STEP_MS);

export function base32Decode(secret: string): Buffer {
  const clean = secret.replace(/[\s=]/g, "").toUpperCase();
  const bytes: number[] = [];
  let bits = 0;
  let value = 0;
  for (const ch of clean) {
    const v = ALPHABET.indexOf(ch);
    if (v < 0) throw new Error(`not base32: ${ch}`);
    value = (value << 5) | v;
    bits += 5;
    if (bits >= 8) {
      bits -= 8;
      bytes.push((value >>> bits) & 0xff);
    }
  }
  return Buffer.from(bytes);
}

export function totp(secret: string, step: number): string {
  const counter = Buffer.alloc(8);
  counter.writeBigUInt64BE(BigInt(step));
  const h = createHmac("sha1", base32Decode(secret)).update(counter).digest();
  const o = h[h.length - 1] & 0x0f;
  const n = ((h[o] & 0x7f) << 24) | (h[o + 1] << 16) | (h[o + 2] << 8) | h[o + 3];
  return String(n % 1_000_000).padStart(6, "0");
}

// 마지막으로 쓴 단계 다음에 쓸 수 있는 단계: 지금 단계, 지금이 아직 마지막 단계면 그다음(t+1).
export const nextStep = (lastUsed: number, now = stepAt()) => Math.max(lastUsed + 1, now);

// 서버가 받을 수 있는 어느 단계의 번호와도 다른 6자리.
export function wrongCode(secret: string, around = stepAt()): string {
  const valid = new Set([-2, -1, 0, 1, 2].map((d) => totp(secret, around + d)));
  for (let n = Number(totp(secret, around)) + 500_000; ; n += 1) {
    const code = String(n % 1_000_000).padStart(6, "0");
    if (!valid.has(code)) return code;
  }
}
