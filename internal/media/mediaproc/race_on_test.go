//go:build race

package mediaproc

// raceEnabled: the race detector slows CPU-bound code several-fold, so the
// processing-time acceptance check only runs in normal builds.
const raceEnabled = true
