import { execFile } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync } from "node:fs";
import { readFile } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";

const KEYCHAIN_DATE = /^\s*"(cdat|mdat)"<timedate>=.*?"([0-9]{14}Z)/;
const KEYRING_PREFIX = "go-keyring-base64:";
const FORCE_FILE_TOKEN_STORAGE = "AGY_CLI_FORCE_FILE_TOKEN_STORAGE";

export interface KeychainCommandOptions {
  program?: string;
  timeoutMs?: number;
}

export interface CredentialStampReaderOptions {
  agyDir?: string;
  keychain?: boolean;
  platform?: string;
  security?: KeychainCommandOptions;
  env?: NodeJS.ProcessEnv | Record<string, string | undefined>;
}

// A sign-in stamp has to change when the account changes, and only then. agy rewrites its stored token at every
// hourly access-token refresh, so the keychain item's dates and the token file's size and mtime change for the same
// account too; replacing every agy acp process each hour drops live streams for nothing. The stamp is therefore who
// the token belongs to: the signed-in email and the refresh token, both hashed, never kept or logged in the clear.
// A token that does not parse falls back to a hash of its whole content, which still changes with any new sign-in.
const digest = (value: string): string => createHash("sha256").update(String(value)).digest("hex").slice(0, 16);

function fileStorageMode(env: NodeJS.ProcessEnv | Record<string, string | undefined> = process.env): "auto" | "force" | "off" {
  const raw = env?.[FORCE_FILE_TOKEN_STORAGE];
  if (raw === undefined) return "auto";
  return /^(?:1|true)$/i.test(String(raw).trim()) ? "force" : "off";
}

function parseToken(text: unknown): { identity: string; valid: boolean } {
  const raw = String(text ?? "").trim();
  if (!raw) return { identity: `content:${digest("")}`, valid: false };
  let json = raw;
  if (raw.startsWith(KEYRING_PREFIX)) {
    try {
      json = Buffer.from(raw.slice(KEYRING_PREFIX.length), "base64").toString("utf8").trim();
    } catch {
      return { identity: `content:${digest(raw)}`, valid: false };
    }
    if (!json) return { identity: `content:${digest(raw)}`, valid: false };
  }
  try {
    const value: unknown = JSON.parse(json);
    const root = value !== null && typeof value === "object" ? (value as Record<string, unknown>) : undefined;
    const token =
      root?.token !== null && typeof root?.token === "object" ? (root.token as Record<string, unknown>) : root;
    const email = typeof root?.id_token_email === "string" ? root.id_token_email : "";
    const refresh = typeof token?.refresh_token === "string" ? token.refresh_token : "";
    const access = typeof token?.access_token === "string" ? token.access_token : "";
    if (email.trim() || refresh.trim()) {
      return { identity: `account:${digest(email)}:${digest(refresh)}`, valid: true };
    }
    return { identity: `content:${digest(raw)}`, valid: Boolean(access.trim()) };
  } catch {
    return { identity: `content:${digest(raw)}`, valid: false };
  }
}

export function signInIdentity(text: unknown): string {
  return parseToken(text).identity;
}

async function readTokenFileState(
  agyDir: string,
): Promise<{ identity: string | null; stamp: string; valid: boolean } | null> {
  try {
    const { identity, valid } = parseToken(await readFile(join(agyDir, "antigravity-oauth-token"), "utf8"));
    return { identity, stamp: `file:${identity}`, valid };
  } catch (error) {
    return (error as NodeJS.ErrnoException | null)?.code === "ENOENT"
      ? { identity: null, stamp: "file:none", valid: false }
      : null;
  }
}

export async function tokenFileStamp(agyDir: string): Promise<string | null> {
  const state = await readTokenFileState(agyDir);
  return state ? state.stamp : null;
}

function isKeychainItemMissing(error: unknown): boolean {
  return Boolean(error && typeof error === "object" && (error as { code?: unknown }).code === 44);
}

// The item's dates, read without its secret: a cheap check of whether the item was written at all.
export function keychainStamp({ program = "/usr/bin/security", timeoutMs = 5e3 }: KeychainCommandOptions = {}): Promise<string | null> {
  return new Promise((resolve) => {
    execFile(
      program,
      ["find-generic-password", "-s", "gemini", "-a", "antigravity"],
      { timeout: timeoutMs, maxBuffer: 65536, encoding: "utf8", windowsHide: true },
      (error, stdout) => {
        if (error) {
          resolve(isKeychainItemMissing(error) ? "keychain:none" : null);
          return;
        }
        const dates: { cdat?: string; mdat?: string } = {};
        for (const line of String(stdout).split("\n")) {
          const m = KEYCHAIN_DATE.exec(line);
          if (m?.[1] && m[2]) {
            dates[m[1] as "cdat" | "mdat"] = m[2];
          }
        }
        resolve(dates.mdat ? `keychain:${dates.cdat || ""}:${dates.mdat}` : null);
      },
    );
  });
}

// The item's identity, read only after its dates changed. null when it cannot be read.
export function keychainIdentity({
  program = "/usr/bin/security",
  timeoutMs = 5e3,
}: KeychainCommandOptions = {}): Promise<string | null> {
  return new Promise((resolve) => {
    execFile(
      program,
      ["find-generic-password", "-s", "gemini", "-a", "antigravity", "-w"],
      { timeout: timeoutMs, maxBuffer: 65536, encoding: "utf8", windowsHide: true },
      (error, stdout) => {
        if (error) {
          resolve(isKeychainItemMissing(error) ? "keychain:none" : null);
          return;
        }
        resolve(`keychain:${signInIdentity(stdout)}`);
      },
    );
  });
}

function canonicalKeychainStamp(item: string): string {
  if (item === "keychain:none") return "none";
  if (item.startsWith("keychain:account:") || item.startsWith("keychain:content:")) {
    return item.slice("keychain:".length);
  }
  return item;
}

export function credentialStampReader({
  agyDir = "",
  keychain = false,
  platform = process.platform,
  security,
  env = {},
}: CredentialStampReaderOptions = {}): () => Promise<string | null> {
  const useKeychain = keychain && platform === "darwin";
  let seenDates: string | undefined;
  let seenIdentity: string | undefined;

  const keychainItem = async (): Promise<string | null> => {
    const dates = await keychainStamp(security);
    if (dates === null || dates === "keychain:none") {
      seenDates = undefined;
      seenIdentity = undefined;
      return dates;
    }
    if (dates === seenDates && seenIdentity) return seenIdentity;
    const identity = await keychainIdentity(security);
    // Unreadable secret (e.g. non-interactive launchd): use cdat only when available so hourly mdat access-token refreshes
    // do not trigger spurious agy acp restarts; retry -w only when dates change again.
    if (identity === null) {
      const cdat = dates.split(":")[1];
      const fallback = cdat ? `keychain:cdat:${cdat}` : dates;
      seenDates = dates;
      seenIdentity = fallback;
      return fallback;
    }
    if (identity === "keychain:none") {
      seenDates = undefined;
      seenIdentity = undefined;
      return identity;
    }
    seenDates = dates;
    seenIdentity = identity;
    return identity;
  };

  return async (): Promise<string | null> => {
    const mode = fileStorageMode(env);
    if (mode === "off" && useKeychain) {
      const item = await keychainItem();
      return item === null ? null : canonicalKeychainStamp(item);
    }
    const file = await readTokenFileState(agyDir);
    if (file === null) return null;
    if (mode === "force" || (mode === "auto" && file.valid)) {
      seenDates = undefined;
      seenIdentity = undefined;
      return file.identity ?? "none";
    }
    if (!useKeychain) {
      return file.identity ?? "none";
    }
    const item = await keychainItem();
    if (item === null) return null;
    const canonical = canonicalKeychainStamp(item);
    if (file.identity === null) return canonical;
    return canonical === "none" ? file.identity : `${file.identity} ${canonical}`;
  };
}

// agy keeps its sign-in in the OS keyring, or in antigravity-oauth-token in its data directory where it can't use the
// keyring (an SSH session, say). After saving a token to the keyring, agy deletes that file as a leftover copy, so an
// agy Persona starts from the login session would sign out every agy that uses the file (#19904). While the file
// exists, keep this agy on it too; a value the environment already sets wins.
export function fileSignInEnv(env: NodeJS.ProcessEnv | Record<string, string | undefined> = process.env): Record<string, string> {
  if (env[FORCE_FILE_TOKEN_STORAGE] !== undefined) return {};
  const agyDir = env.ANTIGRAVITY_CLI_CONFIG_DIR || join(env.HOME || homedir(), ".gemini", "antigravity-cli");
  return existsSync(join(agyDir, "antigravity-oauth-token")) ? { [FORCE_FILE_TOKEN_STORAGE]: "1" } : {};
}
