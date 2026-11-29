// Package engine is the gatherer of the run engine. It reads the store, the
// git host, the factory repository and the configuration, and fills the
// snapshot that internal/orchestrator decides on. It also carries out the
// approval of a quick-lane goal (record 0003). It is not pure: it reads and
// writes. The decisions stay in internal/orchestrator, and the pure parts of
// this package (ParseGoalLines, PlanGoal, the trust predicates) make no call
// to the host or the store.
//
// Rule for every part: a read that failed, was cut short, came back partial
// or damaged is a failed orchestrator.Read with a short code. It is never a
// zero value that reads as fine. Text from the git host (titles, bodies,
// logins, label names) is never put in a code or an error.
package engine
