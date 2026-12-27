package hostfiles

// Free is the bytes free to this user on dir's disk; -1 unknown.
func Free(dir string) int64 { return freeSpace(dir) }
