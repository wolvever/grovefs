package packfs

// RevisionSource identifies the source for a copy or move. An empty
// revision selects the working tree. A copy can also read a retained
// revision or an archive ID.
type RevisionSource struct {
	Path     string `json:"path"`
	Revision string `json:"revision,omitempty"`
}

// RevisionOperation applies one edit within an atomic publication.
// Write and import consume an upload scoped to Path.
type RevisionOperation struct {
	Op           string          `json:"op"`
	Path         string          `json:"path"`
	Mode         string          `json:"mode,omitempty"`
	From         *RevisionSource `json:"from,omitempty"`
	Overwrite    bool            `json:"overwrite,omitempty"`
	UploadID     string          `json:"uploadId,omitempty"`
	Completion   Completion      `json:"completion,omitempty"`
	Recursive    bool            `json:"recursive,omitempty"`
	ContentsOnly bool            `json:"contentsOnly,omitempty"`
}

// RevisionRequest applies operations in order and publishes them together.
type RevisionRequest struct {
	Operations []RevisionOperation `json:"operations"`
}
