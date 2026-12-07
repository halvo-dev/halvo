package store

// ClaimCandidateSQL is the claim query, exported for the plan test of
// SPEC-0008 D63 (an index scan on outbox_claim, never a table scan).
const ClaimCandidateSQL = claimCandidate
