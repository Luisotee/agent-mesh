package termhost

// ptyProc is a terminal's program on its pseudo-terminal: the master side to read and write, and the process.
type ptyProc interface {
	Read(p []byte) (int, error)
	Write(p []byte) (int, error)
	Resize(cols, rows uint16) error
	// Close closes the master side (on Windows, the pseudo console: its programs get a close event).
	Close() error
	Pid() int
	// Kill ends the program at once (on Windows, everything it started too).
	Kill() error
	// Wait waits for the program to exit: its exit code, or -1 and the signal that ended it.
	Wait() (code, sig int32)
}
