/** 'tcp' means the server knows the port isn't HTTP; absent means it can't tell. */
export type ForwardScheme = 'http' | 'https' | 'tcp'

interface ForwardTarget {
  copyText: string
  copyNoun: 'URL' | 'address'
  openUrl?: string
}

export function forwardTarget({ scheme, localPort }: { scheme?: ForwardScheme; localPort: number }): ForwardTarget {
  const address = `localhost:${localPort}`
  if (scheme === 'tcp') return { copyText: address, copyNoun: 'address' }
  // Many web apps run on ports the server can't classify: keep Open, but copy
  // the bare address, which works in a browser and in any other client.
  if (!scheme) return { copyText: address, copyNoun: 'address', openUrl: `http://${address}` }
  const url = `${scheme}://${address}`
  return { copyText: url, copyNoun: 'URL', openUrl: url }
}
