const API_BASE_URL = (import.meta.env.VITE_API_BASE_URL || "").replace(/\/$/, "");

// ── Auth token ────────────────────────────────────────────────────────────────

// Module-level token — kept in sync with localStorage and the React state.
// Read via getAuthToken(); write via setAuthToken().
let _token = localStorage.getItem("bl_token") || "";

export function setAuthToken(t) {
  _token = t;
  if (t) localStorage.setItem("bl_token", t);
  else localStorage.removeItem("bl_token");
}

export function getAuthToken() {
  return _token;
}

// ── AuthError ─────────────────────────────────────────────────────────────────

// Thrown by fetchJSON when the server returns 401.
// App.jsx catches this and shows the login screen.
export class AuthError extends Error {
  constructor() {
    super("Unauthorized");
    this.status = 401;
  }
}

// ── fetchJSON ─────────────────────────────────────────────────────────────────

async function fetchJSON(path, options = {}) {
  const headers = { ...(options.headers || {}) };
  if (_token) headers["Authorization"] = `Bearer ${_token}`;

  const response = await fetch(`${API_BASE_URL}${path}`, {
    cache: "no-store",
    ...options,
    headers,
  });

  if (response.status === 401) throw new AuthError();
  if (!response.ok) throw new Error(`Request failed: ${response.status}`);
  return response.json();
}

export { API_BASE_URL, fetchJSON };
