package apischema

type TerminalOpenRequest struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
	// Agent, when set, runs that ACP agent's login command (its registry
	// command plus Args) in the PTY instead of the interactive shell.
	Agent string   `json:"agent,omitempty"`
	Args  []string `json:"args,omitempty"`
	// ID, when set, names the shell: it then outlives this stream, and a
	// later open with the same ID in the same sign-in finds it again, with
	// its latest output. A shell with no ID ends with its stream.
	ID string `json:"id,omitempty"`
}

type ContainerOpenRequest struct {
	ContainerID string `json:"containerId"`
	Shell       string `json:"shell"`
	Cols        int    `json:"cols"`
	Rows        int    `json:"rows"`
}
