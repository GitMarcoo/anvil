// Messages written while Claude works, kept per agent in this browser tab.
// They have ids, and sending one outlives the chat: leaving it during a send
// must not leave the message in the queue, to go out a second time.

export type QueuedMessage = {
  id: string; text: string;
  // Set from the moment it is sent until that is known to have worked. It may
  // have arrived although no answer came, so it never goes out by itself again:
  // the person sends it once more or removes it, also after a reload.
  tried?: boolean;
};
type Change = (queue: QueuedMessage[]) => QueuedMessage[];

const inFlight = new Set<string>();
const listeners = new Map<string, Set<(change: Change) => void>>();
let last = 0;

export function queuedMessage(text: string): QueuedMessage {
  return { id: `${Date.now().toString(36)}-${++last}`, text };
}

export function readQueue(key: string): QueuedMessage[] {
  try {
    const stored = JSON.parse(sessionStorage.getItem(key) || "[]") as (string | QueuedMessage)[];
    // Older versions kept only the texts.
    return stored.map((item) => typeof item === "string" ? queuedMessage(item) : item);
  } catch { return []; }
}

export function writeQueue(key: string, queue: QueuedMessage[]) {
  try {
    if (queue.length) sessionStorage.setItem(key, JSON.stringify(queue));
    else sessionStorage.removeItem(key);
  } catch { /* storage full or off */ }
}

export const isSending = (message: QueuedMessage) => inFlight.has(message.id);

// change changes the stored queue and that of an open chat, if any.
function change(key: string, by: Change) {
  writeQueue(key, by(readQueue(key)));
  listeners.get(key)?.forEach((listener) => listener(by));
}

// sendQueued sends messages as one and takes them out of the queue when that
// worked, also when the chat that started it is gone by then.
export async function sendQueued(key: string, messages: QueuedMessage[], send: (text: string) => Promise<boolean>) {
  const ids = new Set(messages.map((message) => message.id));
  ids.forEach((id) => inFlight.add(id));
  change(key, (queue) => queue.map((message) => ids.has(message.id) ? { ...message, tried: true } : message));
  let sent = false;
  try { sent = await send(messages.map((message) => message.text).join("\n\n")); } finally {
    ids.forEach((id) => inFlight.delete(id));
    // A new list also when nothing was sent, so the chat shows it again.
    change(key, (queue) => queue.filter((message) => !sent || !ids.has(message.id)));
  }
  return sent;
}

export function onQueueChange(key: string, listener: (change: Change) => void) {
  const all = listeners.get(key) || new Set();
  listeners.set(key, all.add(listener));
  return () => { all.delete(listener); };
}
