package packfs

// Index only the upload candidates. The server accepts at most MaxCopies
// references and SyncChanges never has to request a full remote listing.
func fileIndex(files map[string]File, remote string, changed []string, src map[string]*item) map[string]FileCopy {
	index := make(map[string]FileCopy, min(len(changed), MaxCopies))
	for _, name := range changed {
		v := src[name]
		if name != remote && !v.Directory && v.Digest != "" {
			index[v.Digest] = FileCopy{}
			if len(index) == MaxCopies {
				break
			}
		}
	}
	for _, f := range files {
		if f.Path == remote || f.Directory || f.Symlink != "" || f.Verification != "" {
			continue
		}
		if prior, ok := index[f.Digest]; ok && (prior.From == "" || f.Path < prior.From) {
			index[f.Digest] = FileCopy{From: f.Path, Digest: f.Digest}
		}
	}
	return index
}
