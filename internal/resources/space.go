package resources

// DiskSpace is the size of the disk a path is on and what is free for this
// user, in megabytes.
func DiskSpace(path string) (total, free int64, err error) { return statfs(path) }
