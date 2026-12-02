//go:build !darwin

package tree

// The trash integration and its extended-metadata policy target macOS.
func checkMetadata(string) error { return nil }
