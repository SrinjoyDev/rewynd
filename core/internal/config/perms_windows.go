//go:build windows

package config

// TightenPerms changes nothing on Windows: the data directory sits in the user's profile, whose
// ACL already keeps other accounts out, and Unix modes have no meaning for that ACL.
func TightenPerms(dir string, logf func(string, ...any)) error { return nil }
