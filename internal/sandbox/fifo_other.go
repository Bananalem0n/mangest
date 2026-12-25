//go:build !unix

package sandbox

import (
	"errors"
	"os"
)

func singleLink(os.FileInfo) bool                { return false }
func openFIFO(string, int) (*os.File, error)     { return nil, errors.New("runner FIFO requires Unix") }
func readFIFO(f *os.File, b []byte) (int, error) { return f.Read(b) }
