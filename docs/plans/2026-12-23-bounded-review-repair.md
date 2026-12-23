# Bounded review and repair plan

1. Add opt-in repair configuration with a hard maximum of two cycles.
2. Persist versioned review results and expose them in CLI/API run details.
3. Supply bounded candidate diff and verification evidence to the review stage.
4. Route failed checks through review only when repair is enabled.
5. Implement bounded repair, repeat-finding detection, evidence invalidation, and human escalation.
6. Add deterministic tests for repair, failure, malformed output, budget exhaustion, and independent approval.
7. Run targeted, race, and full verification; review the complete diff independently.
