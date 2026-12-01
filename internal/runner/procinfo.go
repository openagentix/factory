package runner

// ProcInfo says which process the runner started, as soon as it is running.
// The agent leads a process group of its own on systems that have groups:
// Pgid is then the same as Pid. Pgid is 0 where there are no groups.
type ProcInfo struct {
	Pid  int
	Pgid int
	// Dir is the run directory, as the runner named it.
	Dir string
}
