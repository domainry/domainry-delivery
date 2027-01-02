package attachment

// Scope distinguishes two owners whose user-visible IDs may be identical.
// The build belongs to the upload, so history stays readable through the run.
type Scope struct {
	kind string
	id   string
}

const (
	FeatureKind    = "feature"
	AcceptanceKind = "acceptance"
)

func ForFeature(id string) Scope    { return Scope{kind: FeatureKind, id: id} }
func ForAcceptance(id string) Scope { return Scope{kind: AcceptanceKind, id: id} }
func (s Scope) ID() string          { return s.id }
func (s Scope) Kind() string        { return s.kind }

func (s Scope) Limit() int {
	switch s.kind {
	case FeatureKind:
		return MaxPerFeature
	case AcceptanceKind:
		return MaxPerAcceptanceReview
	default:
		return 0
	}
}

type Metadata struct {
	ID             string `json:"id"`
	Filename       string `json:"filename"`
	ContentType    string `json:"content_type"`
	Bytes          int64  `json:"bytes"`
	SHA256         string `json:"sha256"`
	ContentRef     string `json:"content_ref"`
	Active         bool   `json:"active"`
	Revision       uint64 `json:"revision"`
	RemoveClientID string `json:"-"`
	CreatedBy      string `json:"created_by"`
	DeviceID       string `json:"device_id"`
	RemoveDeviceID string `json:"remove_device_id,omitempty"`
	CreatedAt      int64  `json:"created_at"`
	BuildID        string `json:"-"`
}

// SameUpload compares the immutable receipt facts, including the exact
// executable registration even when the same source is built twice.
func (m Metadata) SameUpload(other Metadata) bool {
	return m.ID == other.ID && m.BuildID == other.BuildID && m.Filename == other.Filename &&
		m.SHA256 == other.SHA256 && m.CreatedBy == other.CreatedBy && m.DeviceID == other.DeviceID
}

type Download struct {
	Attachment Metadata `json:"attachment"`
	Data       string   `json:"data"`
}
