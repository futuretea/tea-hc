package proto

// TokenCreateParams creates a named scoped pairing token on the daemon (admin-only).
type TokenCreateParams struct {
	Label         string   `json:"label"`
	Role          string   `json:"role"` // "readonly" | "agent" | "admin"
	AllowedRoots  []string `json:"allowedRoots,omitempty"`
	AllowExec     bool     `json:"allowExec,omitempty"`
	AllowTerminal *bool    `json:"allowTerminal,omitempty"`
	AllowWrite    *bool    `json:"allowWrite,omitempty"`
	AllowAgent    *bool    `json:"allowAgent,omitempty"`
	AllowApprove  bool     `json:"allowApprove,omitempty"`
	TTLSeconds    int64    `json:"ttlSeconds,omitempty"`
}

// TokenSummary is the redacted projection of a scoped token (never contains connectCode).
type TokenSummary struct {
	ID            string   `json:"id"`
	Label         string   `json:"label"`
	Role          string   `json:"role"`
	AllowedRoots  []string `json:"allowedRoots,omitempty"`
	AllowExec     bool     `json:"allowExec"`
	AllowTerminal bool     `json:"allowTerminal"`
	AllowWrite    bool     `json:"allowWrite"`
	AllowAgent    bool     `json:"allowAgent"`
	AllowApprove  bool     `json:"allowApprove"`
	Capabilities  []string `json:"capabilities,omitempty"`
	CreatedAt     string   `json:"createdAt"`
	ExpiresAt     string   `json:"expiresAt,omitempty"`
	Expired       bool     `json:"expired,omitempty"`
}

// TokenCreateResult returns the created token metadata and its one-time pairing URI.
type TokenCreateResult struct {
	Token      TokenSummary `json:"token"`
	PairingURI string       `json:"pairingUri,omitempty"`
}

// TokenRevokeParams revokes an existing scoped token by ID (admin-only).
type TokenRevokeParams struct {
	TokenID string `json:"tokenId"`
}

// FileStatParams requests metadata for a remote file or directory.
type FileStatParams struct {
	Path string `json:"path"`
}

// FileStatResult describes a remote path (SHA256 populated for regular files within limit).
type FileStatResult struct {
	Exists  bool   `json:"exists"`
	IsDir   bool   `json:"isDir,omitempty"`
	Size    int64  `json:"size,omitempty"`
	Mode    uint32 `json:"mode,omitempty"`
	ModTime string `json:"modTime,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
}

// FileGetParams reads a bounded byte chunk from a remote regular file.
type FileGetParams struct {
	Path   string `json:"path"`
	Offset int64  `json:"offset,omitempty"`
	Length int    `json:"length,omitempty"`
}

// FileGetResult returns one base64-encoded chunk plus final SHA256 on EOF.
type FileGetResult struct {
	DataBase64 string `json:"dataBase64"`
	Offset     int64  `json:"offset"`
	Size       int64  `json:"size"`
	EOF        bool   `json:"eof"`
	SHA256     string `json:"sha256,omitempty"`
}

// FilePutParams uploads a chunk (or complete file when Offset==0 && Final) into a staged temp file.
type FilePutParams struct {
	UploadID       string `json:"uploadId,omitempty"`
	Path           string `json:"path"`
	Offset         int64  `json:"offset,omitempty"`
	DataBase64     string `json:"dataBase64"`
	Final          bool   `json:"final"`
	Overwrite      bool   `json:"overwrite,omitempty"`
	ExpectedSHA256 string `json:"expectedSha256,omitempty"`
}

// FilePutResult reports upload progress or final verified commit metadata.
type FilePutResult struct {
	UploadID     string `json:"uploadId,omitempty"`
	BytesWritten int64  `json:"bytesWritten"`
	Final        bool   `json:"final"`
	SHA256       string `json:"sha256,omitempty"`
}

// AuditRecentParams queries recent redacted audit entries on the daemon (admin-only).
type AuditRecentParams struct {
	Limit      int    `json:"limit,omitempty"`
	TokenID    string `json:"tokenId,omitempty"`
	Method     string `json:"method,omitempty"`
	OnlyErrors bool   `json:"onlyErrors,omitempty"`
}
