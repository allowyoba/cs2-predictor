package diagnostics

import (
	"errors"
	"flag"
	"io"
)

// ParseFlags accepts flags only. The default parser includes rejected values in errors.
func ParseFlags(flags *flag.FlagSet, args []string, stderr io.Writer) (ok bool, exitCode int) {
	flags.SetOutput(io.Discard)
	err := flags.Parse(args)
	if err == nil && flags.NArg() == 0 {
		return true, 0
	}
	flags.SetOutput(stderr)
	flags.Usage()
	if errors.Is(err, flag.ErrHelp) {
		return false, 0
	}
	return false, 2
}
