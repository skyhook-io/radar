const SOURCE_NAMES: Record<string, string> = {
  hubble: 'Hubble',
  beyla: 'Beyla',
  caretta: 'Caretta',
  calico: 'Calico',
  istio: 'Istio',
}

/** A traffic source's product name, as people write it. */
export function trafficSourceName(source: string): string {
  return SOURCE_NAMES[source] ?? source.charAt(0).toUpperCase() + source.slice(1)
}
