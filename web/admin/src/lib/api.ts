import { accessToken, redirectToLogin, SignedOut } from "./auth";

export const API_URL = import.meta.env.VITE_API_URL as string;
export const ACCOUNTS_URL = import.meta.env.VITE_ACCOUNTS_URL as string;

export type FieldError = { field: string; code: string; message?: string };

// ApiError is an RFC 9457 problem response.
export class ApiError extends Error {
  status: number;
  code: string;
  errors: FieldError[];
  constructor(status: number, body: { code?: string; detail?: string; title?: string; errors?: FieldError[] }) {
    super(body.detail || body.title || `Request failed (${status})`);
    this.status = status;
    this.code = body.code ?? "error";
    this.errors = body.errors ?? [];
  }
}

type Options = { method?: string; body?: unknown; signal?: AbortSignal };

export async function api<T = unknown>(path: string, opts: Options = {}): Promise<T> {
  const send = async (force: boolean) => {
    let tok: string;
    try {
      tok = await accessToken(force);
    } catch (e) {
      if (e instanceof SignedOut) redirectToLogin();
      throw e;
    }
    return fetch(API_URL + path, {
      method: opts.method ?? (opts.body === undefined ? "GET" : "POST"),
      headers: {
        Authorization: `Bearer ${tok}`,
        ...(opts.body !== undefined ? { "Content-Type": "application/json" } : {}),
      },
      body: opts.body === undefined ? undefined : JSON.stringify(opts.body),
      signal: opts.signal,
    });
  };
  const read = async (res: Response) => {
    const text = await res.text();
    return text ? JSON.parse(text) : {};
  };
  let res = await send(false);
  let body = res.status === 204 ? {} : await read(res);
  // 401 means an expired/revoked token, except step-up (recent MFA needed).
  if (res.status === 401 && body.code !== "step_up_required") {
    res = await send(true);
    body = res.status === 204 ? {} : await read(res);
    if (res.status === 401 && body.code !== "step_up_required") redirectToLogin();
  }
  if (res.status === 204) return undefined as T;
  if (!res.ok) {
    const err = new ApiError(res.status, body);
    if (err.code === "step_up_required") {
      // Recent MFA is needed: re-authenticate and come back here.
      if (confirm(err.message + "\n\nVerify now?")) redirectToLogin({ stepUp: true });
    }
    throw err;
  }
  return body as T;
}

export const storePath = (storeId: string, path = "") => `/admin/v1/stores/${storeId}${path}`;
