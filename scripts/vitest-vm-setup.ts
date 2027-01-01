import { afterAll } from 'vitest'

// A VM context shares Node's Response, whose json() builds objects with another
// context's prototypes. React Query doesn't recognise those as plain data, so it
// would treat an identical refetch as a change, which no browser does. Every file
// in the worker shares the prototype, so each puts Node's own method back. Node's
// method is kept on the prototype: a file whose tests are all skipped never runs
// afterAll, and the next would take that file's replacement for Node's.
const nodeJsonKey = Symbol.for('radar.test.nodeResponseJson')
const proto = Response.prototype as Response & { [nodeJsonKey]?: Response['json'] }
// Kept from a test that replaces JSON.parse.
const parseJson = JSON.parse
const nodeJson = (proto[nodeJsonKey] ??= proto.json)
proto.json = async function (this: Response) {
  return parseJson(await this.text())
}
afterAll(() => {
  proto.json = nodeJson
})
