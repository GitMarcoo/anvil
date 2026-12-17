import { useEffect, useState } from "react";

// A finished run: an agent that was working went idle or waits for someone, or
// its sandbox failed.
export type Finish = { key: string; workspaceId: string; threadId?: string; name: string; detail: string; needsYou: boolean; quiet?: boolean };

// An agent that doesn't report its state only went quiet, as far as Anvil knows.
function finishTitle(finish: Finish) {
  return finish.needsYou ? `${finish.name} needs you` : finish.quiet ? `${finish.name} went quiet` : `${finish.name} finished`;
}

// Alert preferences live in this browser only, like the other per-person
// conveniences (layout, IDE host).
const soundKey = "anvil.finishSound";
const notifyKey = "anvil.finishNotify";

function readFlag(key: string) {
  try { return window.localStorage.getItem(key) === "1"; } catch { return false; }
}

function writeFlag(key: string, on: boolean) {
  try { window.localStorage.setItem(key, on ? "1" : "0"); } catch { /* storage blocked */ }
}

let audio: AudioContext | null = null;

// playClink strikes a short metallic note: a few inharmonic partials that ring
// out fast, made in the browser so no sound file ships.
function playClink() {
  try {
    audio = audio || new AudioContext();
    if (audio.state === "suspended") void audio.resume();
    const start = audio.currentTime, out = audio.createGain();
    out.gain.value = 0.16;
    out.connect(audio.destination);
    [[1870, 1], [3020, 0.55], [4710, 0.35], [6390, 0.2]].forEach(([frequency, level], i) => {
      const oscillator = audio!.createOscillator(), gain = audio!.createGain();
      oscillator.frequency.value = frequency;
      gain.gain.setValueAtTime(level, start);
      gain.gain.exponentialRampToValueAtTime(0.0008, start + 0.9 - i * 0.15);
      oscillator.connect(gain).connect(out);
      oscillator.start(start);
      oscillator.stop(start + 1);
    });
  } catch { /* audio unavailable */ }
}

// playFinishSound clinks when the person turned the sound on.
export function playFinishSound() {
  if (readFlag(soundKey)) playClink();
}

// announceFinish plays the clink and, while the tab is in the background,
// sends a browser notification, each only when the person turned it on.
export function announceFinish(finish: Finish, onOpen: () => void) {
  playFinishSound();
  if (!document.hidden || !readFlag(notifyKey) || typeof Notification === "undefined" || Notification.permission !== "granted") return;
  try {
    const notification = new Notification(finishTitle(finish), { body: finish.detail, icon: "/ui/favicon.svg", tag: finish.key });
    notification.onclick = () => { window.focus(); onOpen(); notification.close(); };
  } catch { /* notifications unavailable */ }
}

// FinishToasts lists finished runs with a way to open each one.
export function FinishToasts({ finishes, onOpen, onDismiss }: { finishes: Finish[]; onOpen: (finish: Finish) => void; onDismiss: (key: string) => void }) {
  if (finishes.length === 0) return null;
  return <div className="finish-toasts" role="status" aria-live="polite">
    {finishes.map((finish) => <FinishToast key={finish.key} finish={finish} onOpen={onOpen} onDismiss={onDismiss} />)}
  </div>;
}

function FinishToast({ finish, onOpen, onDismiss }: { finish: Finish; onOpen: (finish: Finish) => void; onDismiss: (key: string) => void }) {
  // Alerts close themselves after a while, like messages, but stay longer.
  useEffect(() => {
    const timer = window.setTimeout(() => onDismiss(finish.key), 30000);
    return () => window.clearTimeout(timer);
  }, [finish.key, onDismiss]);
  return <div className="finish-toast">
    <span className={`status-dot ${finish.needsYou ? "state-needs-you" : "state-active"}`} />
    <span><strong>{finishTitle(finish)}</strong><small>{finish.detail}</small></span>
    <button type="button" className="finish-open" onClick={() => { onOpen(finish); onDismiss(finish.key); }}>Open</button>
    <button type="button" className="finish-dismiss" aria-label={`Dismiss ${finish.name}`} onClick={() => onDismiss(finish.key)}>×</button>
  </div>;
}

// AlertsPanel is the Settings section for how this browser announces finished runs.
export function AlertsPanel() {
  const [sound, setSound] = useState(() => readFlag(soundKey));
  const [notify, setNotify] = useState(() => readFlag(notifyKey) && typeof Notification !== "undefined" && Notification.permission === "granted");
  const [note, setNote] = useState("");
  const supported = typeof Notification !== "undefined";

  async function toggleNotify() {
    setNote("");
    if (notify) { writeFlag(notifyKey, false); setNotify(false); return; }
    const permission = Notification.permission === "default" ? await Notification.requestPermission() : Notification.permission;
    if (permission !== "granted") { setNote("The browser blocked notifications for Anvil. Allow them in the site settings, then turn this on again."); return; }
    writeFlag(notifyKey, true);
    setNotify(true);
  }

  return <section className="system-panel" aria-labelledby="alerts-title">
    <div className="system-panel-heading"><h2 id="alerts-title">When an agent finishes</h2><span>For this browser</span></div>
    <p className="system-note">Anvil shows a message with an Open button when an agent finishes, needs your answer, or its sandbox fails. Gemini CLI can’t tell Anvil when it is done, so it counts after 90 quiet seconds.</p>
    <div className="settings-toggle">
      <div><strong>Play a sound</strong><small>A short anvil clink.</small></div>
      <div className="settings-toggle-actions">
        <button type="button" className="system-text-button" onClick={playClink}>Try it</button>
        <button type="button" role="switch" aria-checked={sound} aria-label="Play a sound when an agent finishes" className={`settings-switch${sound ? " on" : ""}`} onClick={() => { writeFlag(soundKey, !sound); setSound(!sound); if (!sound) playClink(); }}><span /></button>
      </div>
    </div>
    <div className="settings-toggle">
      <div><strong>Browser notifications</strong><small>{supported ? "Only while the Anvil tab is in the background." : "This browser doesn’t support notifications."}</small></div>
      <button type="button" role="switch" aria-checked={notify} aria-label="Send browser notifications when an agent finishes" className={`settings-switch${notify ? " on" : ""}`} disabled={!supported} onClick={() => void toggleNotify()}><span /></button>
    </div>
    {note && <p className="inline-error" role="alert">{note}</p>}
  </section>;
}
