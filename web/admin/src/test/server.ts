import { http, HttpResponse } from "msw";
import { setupServer } from "msw/node";

export const API = "https://api.sooquna.test";
export const BFF = "https://admin.sooquna.test";

// The BFF hands out a short-lived token; tests override it per case.
export const tokenHandler = http.post(`${BFF}/bff/token`, () => HttpResponse.json({ access_token: "tok-1", expires_in: 600 }));

export const server = setupServer(tokenHandler);
