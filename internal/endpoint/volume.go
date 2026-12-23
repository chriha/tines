package endpoint

// parseMountinfo returns the mount points listed in a Linux mountinfo file.
func parseMountinfo(data string) []string { return nil }

// unmountedVolume is UnmountedVolume for a resolved path and a mount table.
func unmountedVolume(p string, mounts []string) (string, bool) { return "", false }

// volumeRoot is VolumeRoot for a resolved path and a mount table.
func volumeRoot(p string, mounts []string) (string, bool) { return "", false }
