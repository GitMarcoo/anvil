import React, { useEffect, useState } from "react";

export type User = { id: string; email: string; name: string; role: "admin" | "member"; disabled?: boolean; createdAt: string };
export type SignInOption = { id: string; name: string; type: string };
type AuthStatus = { authEnabled: boolean; setupRequired: boolean; user?: User; hasPassword?: boolean; providers?: SignInOption[] };

export async function authRequest<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  if (init.body) headers.set("Content-Type", "application/json");
  const response = await fetch(path, { ...init, headers, signal: AbortSignal.timeout(20000) });
  const text = await response.text();
  if (!response.ok) {
    let message = text;
    try { message = (JSON.parse(text) as { error?: string }).error || text; } catch { /* plain-text error */ }
    throw new Error(message || `Request failed (${response.status})`);
  }
  return (text ? JSON.parse(text) : undefined) as T;
}

const signedOutEvent = "anvil:signed-out";

// Any API call answering 401 means the sign-in ended (expired, signed out
// elsewhere, account disabled): send the app back to the sign-in screen.
let fetchPatched = false;
function watchForSignOut() {
  if (fetchPatched) return;
  fetchPatched = true;
  const original = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const response = await original(input, init);
    if (response.status === 401) {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.href : input.url, window.location.href);
      if (url.origin === window.location.origin && !url.pathname.startsWith("/auth/")) window.dispatchEvent(new Event(signedOutEvent));
    }
    return response;
  };
}

function AuthShell({ title, intro, children, aside }: { title: string; intro: string; children: React.ReactNode; aside?: React.ReactNode }) {
  return <main className="auth-shell">
    <section className="auth-card">
      <div className="auth-brand"><span className="brand-mark" aria-hidden="true"><svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round"><path d="M4 9h12l4-3v5l-4 2H9l-2 4h8" /><path d="M7 17v3h10v-3" /></svg></span><strong>Anvil</strong></div>
      <h1>{title}</h1>
      <p className="auth-intro">{intro}</p>
      {children}
    </section>
    {aside && <aside className="auth-aside">{aside}</aside>}
  </main>;
}

function ProviderButtons({ providers, invite }: { providers?: SignInOption[]; invite?: string }) {
  if (!providers?.length) return null;
  return <div className="auth-providers">
    {providers.map((provider) => <a key={provider.id} className="auth-provider" href={`/auth/oauth/${encodeURIComponent(provider.id)}/start${invite ? `?invite=${encodeURIComponent(invite)}` : ""}`}>Continue with {provider.name}</a>)}
    <div className="auth-divider"><span>or with email</span></div>
  </div>;
}

function AuthError() {
  const text = new URLSearchParams(window.location.search).get("authError");
  return text ? <p className="inline-error" role="alert">{text}</p> : null;
}

function Field({ label, ...props }: { label: string } & React.InputHTMLAttributes<HTMLInputElement>) {
  return <label className="auth-field">{label}<input {...props} /></label>;
}

function SetupScreen({ onDone }: { onDone: () => void }) {
  const [form, setForm] = useState({ setupCode: "", name: "", email: "", password: "" });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const set = (patch: Partial<typeof form>) => setForm((current) => ({ ...current, ...patch }));
  async function submit(event: React.FormEvent) {
    event.preventDefault();
    setBusy(true); setError("");
    try {
      await authRequest("/auth/setup", { method: "POST", body: JSON.stringify(form) });
      onDone();
    } catch (setupError) {
      setError(setupError instanceof Error ? setupError.message : String(setupError));
    } finally { setBusy(false); }
  }
  return <AuthShell title="Set up Anvil" intro="Create the first account. It becomes the administrator, and the workspaces already on this server move to it."
    aside={<>
      <h2>Where is the setup code?</h2>
      <p>Anvil prints it in its log when it starts without accounts. On the Anvil host run:</p>
      <code>sudo journalctl -u anvil | grep setup_code</code>
      <p>Prefer the command line? <code>anvil user create --admin --email you@example.com</code> creates the account instead; restart Anvil afterwards.</p>
    </>}>
    <form className="auth-form" onSubmit={(event) => void submit(event)}>
      <Field label="Setup code" value={form.setupCode} onChange={(event) => set({ setupCode: event.target.value })} placeholder="ABCD-EFGH-JKLM" autoComplete="off" spellCheck={false} required autoFocus />
      <Field label="Name" value={form.name} onChange={(event) => set({ name: event.target.value })} placeholder="Your name" autoComplete="name" />
      <Field label="Email" type="email" value={form.email} onChange={(event) => set({ email: event.target.value })} autoComplete="email" required />
      <Field label="Password" type="password" value={form.password} onChange={(event) => set({ password: event.target.value })} autoComplete="new-password" minLength={10} required />
      <small className="auth-help">At least 10 characters.</small>
      {error && <p className="inline-error" role="alert">{error}</p>}
      <button className="action-button auth-submit" type="submit" disabled={busy}>{busy ? "Creating account…" : "Create admin account"}</button>
    </form>
  </AuthShell>;
}

function LoginScreen({ onDone, providers }: { onDone: () => void; providers?: SignInOption[] }) {
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  async function submit(event: React.FormEvent) {
    event.preventDefault();
    setBusy(true); setError("");
    try {
      await authRequest("/auth/login", { method: "POST", body: JSON.stringify({ email, password }) });
      onDone();
    } catch (loginError) {
      setError(loginError instanceof Error ? loginError.message : String(loginError));
    } finally { setBusy(false); }
  }
  return <AuthShell title="Sign in" intro="Your workspaces, schedules and keys are only visible to you.">
    <AuthError />
    <ProviderButtons providers={providers} />
    <form className="auth-form" onSubmit={(event) => void submit(event)}>
      <Field label="Email" type="email" value={email} onChange={(event) => setEmail(event.target.value)} autoComplete="username" required autoFocus />
      <Field label="Password" type="password" value={password} onChange={(event) => setPassword(event.target.value)} autoComplete="current-password" required />
      {error && <p className="inline-error" role="alert">{error}</p>}
      <button className="action-button auth-submit" type="submit" disabled={busy}>{busy ? "Signing in…" : "Sign in"}</button>
      <small className="auth-help">Forgot your password? An administrator can run <code>anvil user reset-password --email …</code> on the Anvil host.</small>
    </form>
  </AuthShell>;
}

function SignupScreen({ invite, onDone, providers }: { invite: string; onDone: () => void; providers?: SignInOption[] }) {
  const [details, setDetails] = useState<{ email?: string } | null>(null);
  const [invalid, setInvalid] = useState("");
  const [form, setForm] = useState({ name: "", email: "", password: "" });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  useEffect(() => {
    authRequest<{ email?: string }>(`/auth/invites/${encodeURIComponent(invite)}`)
      .then((result) => { setDetails(result); if (result.email) setForm((current) => ({ ...current, email: result.email! })); })
      .catch((inviteError) => setInvalid(inviteError instanceof Error ? inviteError.message : String(inviteError)));
  }, [invite]);
  async function submit(event: React.FormEvent) {
    event.preventDefault();
    setBusy(true); setError("");
    try {
      await authRequest("/auth/signup", { method: "POST", body: JSON.stringify({ ...form, invite }) });
      onDone();
    } catch (signupError) {
      setError(signupError instanceof Error ? signupError.message : String(signupError));
    } finally { setBusy(false); }
  }
  if (invalid) return <AuthShell title="Invite not valid" intro={invalid}><a className="action-button auth-submit" href="/ui/">Go to sign in</a></AuthShell>;
  return <AuthShell title="Join Anvil" intro="You were invited to this Anvil server. Your workspaces stay private to you.">
    <AuthError />
    {details && <ProviderButtons providers={providers} invite={invite} />}
    {!details ? <p className="system-note loading-note"><span className="loader small" /> Checking your invite…</p> :
      <form className="auth-form" onSubmit={(event) => void submit(event)}>
        <Field label="Name" value={form.name} onChange={(event) => setForm({ ...form, name: event.target.value })} autoComplete="name" autoFocus />
        <Field label="Email" type="email" value={form.email} readOnly={!!details.email} onChange={(event) => setForm({ ...form, email: event.target.value })} autoComplete="email" required />
        <Field label="Password" type="password" value={form.password} onChange={(event) => setForm({ ...form, password: event.target.value })} autoComplete="new-password" minLength={10} required />
        <small className="auth-help">At least 10 characters.</small>
        {error && <p className="inline-error" role="alert">{error}</p>}
        <button className="action-button auth-submit" type="submit" disabled={busy}>{busy ? "Creating account…" : "Create account"}</button>
      </form>}
  </AuthShell>;
}

// AuthGate shows setup, sign-in or invite screens until someone is signed in,
// then renders the app for that user.
export function AuthGate({ children }: { children: (user: User | null, signOut: () => Promise<void>) => React.ReactNode }) {
  const [status, setStatus] = useState<AuthStatus | null>(null);
  const [error, setError] = useState("");
  const invite = new URLSearchParams(window.location.search).get("invite");

  async function check() {
    try {
      // A server from before accounts has no /auth/status; run without sign-in.
      const probe = await fetch("/auth/status", { signal: AbortSignal.timeout(20000) });
      if (probe.status === 404) {
        setStatus({ authEnabled: false, setupRequired: false });
        setError("");
        return;
      }
      setStatus(await authRequest<AuthStatus>("/auth/status"));
      setError("");
    } catch (statusError) {
      setError(statusError instanceof Error ? statusError.message : String(statusError));
    }
  }

  useEffect(() => {
    watchForSignOut();
    void check();
    const onSignedOut = () => void check();
    window.addEventListener(signedOutEvent, onSignedOut);
    return () => window.removeEventListener(signedOutEvent, onSignedOut);
  }, []);

  function signedIn() {
    if (invite) window.history.replaceState(null, "", "/ui/");
    void check();
  }

  async function signOut() {
    await authRequest("/auth/logout", { method: "POST" }).catch(() => undefined);
    window.location.assign("/ui/");
  }

  if (!status) {
    return <main className="auth-shell"><section className="auth-card">{error
      ? <><h1>Anvil is not responding</h1><p className="auth-intro">{error}</p><button className="action-button auth-submit" type="button" onClick={() => void check()}>Try again</button></>
      : <p className="system-note loading-note"><span className="loader small" /> Loading…</p>}</section></main>;
  }
  if (!status.authEnabled) return <>{children(null, signOut)}</>;
  if (status.setupRequired) return <SetupScreen onDone={signedIn} />;
  if (!status.user) return invite ? <SignupScreen invite={invite} onDone={signedIn} providers={status.providers} /> : <LoginScreen onDone={signedIn} providers={status.providers} />;
  return <>{children(status.user, signOut)}</>;
}
