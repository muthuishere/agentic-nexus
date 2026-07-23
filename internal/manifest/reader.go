package manifest

import "bytes"

// newBytesReader keeps the yaml decoder import surface tidy.
func newBytesReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }
