import { writeFileSync } from "node:fs"
import { pathToFileURL } from "node:url"

const { default: plugin } = await import(pathToFileURL(process.argv[2]).href)
let contextHook
const ctx = {
  location: { directory: process.argv[3] },
  session: { hook: async (name, fn) => {
    if (name !== "context") throw new Error("unexpected hook " + name)
    contextHook = fn
  } },
}
await plugin.setup(ctx)
async function fire(sessionID) {
  const event = { sessionID, system: [] }
  await contextHook(event)
  return event.system
}
const first = await fire("session-one")
const cached = await fire("session-one")
const missed = await fire("session-two")
writeFileSync(process.env.FAIL_FLAG, "fail")
const failed = await fire("session-three")
console.log(JSON.stringify({ first, cached, missed, failed }))
