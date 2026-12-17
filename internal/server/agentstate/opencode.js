// OpenCode plugin that records what the agent is doing for Anvil, in the file
// named by ANVIL_AGENT_STATE_FILE.
import { renameSync, writeFileSync } from "node:fs"

const file = process.env.ANVIL_AGENT_STATE_FILE
// Commands the agent runs, such as another opencode, must not report here.
delete process.env.ANVIL_AGENT_STATE_FILE

// A subagent's session is busy or waiting on its own, so all are tracked.
const busy = new Set()
const waiting = new Map()
let failed = false
let last = ""

function report() {
  const state = waiting.size ? `waiting ${[...waiting.values()].pop()}` : busy.size ? "working" : failed ? "waiting error" : "idle"
  if (!file || state === last) return
  last = state
  try {
    writeFileSync(`${file}.${process.pid}`, `${state}\n`)
    renameSync(`${file}.${process.pid}`, file)
  } catch {}
}

export const AnvilAgentState = async () => {
  report()
  return {
    event: async ({ event }) => {
      const p = event.properties || {}
      switch (event.type) {
        case "session.status":
          if (p.status?.type === "idle") busy.delete(p.sessionID)
          else { busy.add(p.sessionID); failed = false }
          break
        case "session.error":
          failed = p.error?.name !== "MessageAbortedError"
          break
        case "permission.asked": waiting.set(p.id, "permission"); break
        case "question.asked": waiting.set(p.id, "question"); break
        case "permission.replied":
        case "question.replied":
        case "question.rejected":
          waiting.delete(p.requestID)
          break
        default: return
      }
      report()
    },
  }
}
