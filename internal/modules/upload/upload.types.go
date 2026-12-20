package upload

// Wire types for the upload module (FLAG-14). The module is stateless: it mints a presigned upload
// target and returns the ref the uploaded object will have. Persistence of the ref happens in the
// consuming module (e.g. aisnap's CreateJob stores imageRefs), not here.

// PresignReq asks for a presigned upload target.
type PresignReq struct {
	Kind        string `json:"kind"`        // logical bucket, e.g. "aisnap" | "menu-photo" (allow-listed)
	ContentType string `json:"contentType"` // e.g. "image/jpeg"
	Filename    string `json:"filename"`    // optional; only its extension is used
	SizeBytes   int64  `json:"sizeBytes"`   // optional; when >0 it's checked against the kind's advisory cap
}

// PresignView is the presigned destination plus the ref the object will have after upload.
type PresignView struct {
	UploadURL string            `json:"uploadUrl"` // where the client PUTs the bytes
	Method    string            `json:"method"`    // usually "PUT"
	Headers   map[string]string `json:"headers"`   // headers the client must send on the upload
	ObjectRef string            `json:"objectRef"` // stable storage key
	PublicURL string            `json:"publicUrl"` // what the client passes as an imageRef afterwards
	ExpiresIn int               `json:"expiresInSeconds"`
}
