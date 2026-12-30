interface ObservedCondition { observedGeneration?: number }

/** The controller wrote this condition for an earlier spec than the current one. */
export function isConditionStale(condition: ObservedCondition | undefined, generation?: number): boolean {
  return !!condition?.observedGeneration && !!generation && condition.observedGeneration < generation
}

/** Says that a condition describes an earlier spec, or undefined when all are current. */
export function staleConditionsNote(conditions: ObservedCondition[], generation?: number): string | undefined {
  const observed = conditions.filter(c => isConditionStale(c, generation)).map(c => c.observedGeneration as number)
  return observed.length > 0 ? `Reported for an earlier version of this object (generation ${Math.min(...observed)}, now ${generation}).` : undefined
}
