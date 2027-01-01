import { afterAll } from 'vitest'

// A VM context shares Node's Response, whose json() builds objects with another
// context's prototypes. React Query doesn't recognise those as plain data, so it
// would treat an identical refetch as a change, which no browser does. Every file
// in the worker shares the prototype, so each puts Node's own method back.
const nodeJson = Response.prototype.json
Response.prototype.json = async function (this: Response) {
  return JSON.parse(await this.text())
}
afterAll(() => {
  Response.prototype.json = nodeJson
})
