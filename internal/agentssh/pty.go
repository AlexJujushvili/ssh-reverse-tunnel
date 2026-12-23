package agentssh

import "io"

// shellPTY is a platform pseudo-terminal running a shell process.
type shellPTY interface {
	io.ReadWriteCloser
	Resize(cols, rows uint16) error
	Wait() error
}
