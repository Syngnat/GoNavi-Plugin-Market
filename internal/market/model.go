// Package market implements the shared, reviewed plugin marketplace.
package market

import (
	"encoding/json"
	"errors"
	"github.com/Syngnat/GoNavi-Plugin-Market/internal/marketfilter"
	"time"
)

// Artifact identifies immutable transport bytes, not the installed-content digest.
type Artifact struct {
	URL       string `json:"url"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"sizeBytes"`
	Platform  string `json:"platform"`
	Version   string `json:"version"`
}

// MarketPlugin is the public catalog representation of a published version.
type MarketPlugin struct {
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	Description    string          `json:"description"`
	Author         string          `json:"author"`
	PublisherID    string          `json:"publisherId"`
	Official       bool            `json:"official"`
	Version        string          `json:"version"`
	Category       string          `json:"category,omitempty"`
	MinHostVersion string          `json:"minHostVersion,omitempty"`
	SourceURL      string          `json:"sourceUrl,omitempty"`
	Platforms      []string        `json:"platforms"`
	RatingAverage  float64         `json:"ratingAverage"`
	RatingCount    int64           `json:"ratingCount"`
	DownloadCount  int64           `json:"downloadCount"`
	UpdatedAt      time.Time       `json:"updatedAt"`
	Manifest       json.RawMessage `json:"manifest,omitempty"`
	Artifact       *Artifact       `json:"artifact,omitempty"`
}

// CatalogPage is a bounded page. Cursors are opaque to clients.
type CatalogPage struct {
	FilterVersion int            `json:"filterVersion,omitempty"`
	Items         []MarketPlugin `json:"items"`
	NextCursor    string         `json:"nextCursor,omitempty"`
}

// CatalogQuery contains validated public filters and a bounded offset.
type CatalogQuery struct {
	Filters                            marketfilter.Filters
	Query, Sort, HostVersion, Platform string
	Category                           string
	Limit, Offset                      int
}

// Rating is one mutable review; users may publish multiple reviews and replies.
// Replies have ParentID set and Stars=0; they are excluded from catalog aggregates.
type Rating struct {
	ID        int64     `json:"id"`
	UserID    string    `json:"userId"`
	UserName  string    `json:"userName,omitempty"`
	PluginID  string    `json:"pluginId"`
	ParentID  *int64    `json:"parentId,omitempty"`
	Stars     int       `json:"stars"`
	Body      string    `json:"body"`
	Version   string    `json:"version"`
	Anonymous bool      `json:"anonymous,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	Replies   []Rating  `json:"replies,omitempty"`
}

// Account contains service-assigned privileges, never claims from an OAuth client.
type Account struct {
	ID          string `json:"id"`
	Login       string `json:"login"`
	Role        string `json:"role"`
	PublisherID string `json:"publisherId,omitempty"`
	Official    bool   `json:"official"`
}

// Submission exposes the review state of one immutable package version.
type Submission struct {
	ID          string    `json:"id"`
	PluginID    string    `json:"pluginId"`
	Version     string    `json:"version"`
	State       string    `json:"state"`
	PublisherID string    `json:"publisherId"`
	Reason      string    `json:"reason,omitempty"`
	SHA256      string    `json:"sha256,omitempty"`
	Warning     string    `json:"warning,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// ReviewDetail binds an administrator preview to the exact immutable package bytes.
type ReviewDetail struct {
	Submission Submission      `json:"submission"`
	Manifest   json.RawMessage `json:"manifest,omitempty"`
	Artifact   *Artifact       `json:"artifact,omitempty"`
}

// Audit records a privileged mutation; secrets and raw request bodies are excluded.
type Audit struct {
	ID        int64     `json:"id"`
	ActorID   string    `json:"actorId"`
	Action    string    `json:"action"`
	Subject   string    `json:"subject"`
	Reason    string    `json:"reason,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// Report is a bounded abuse report; handling is an administrator action.
type Report struct {
	PluginID string `json:"pluginId"`
	Reason   string `json:"reason"`
}

// PublisherPlugin is the owner-visible summary of one plugin regardless of state.
type PublisherPlugin struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	LatestVersion    string `json:"latestVersion"`
	LatestState      string `json:"latestState"`
	PublishedVersion string `json:"publishedVersion"`
	SourceURL        string `json:"sourceUrl"`
}

// PublisherPluginPage is one bounded owner-scoped plugin page.
type PublisherPluginPage struct {
	Items      []PublisherPlugin `json:"items"`
	NextCursor string            `json:"nextCursor"`
}

// PublisherSubmissionPage is one bounded owner-scoped submission page.
type PublisherSubmissionPage struct {
	Items      []Submission `json:"items"`
	NextCursor string       `json:"nextCursor"`
}

// PackageInspection is a stateless pre-flight report; it never reserves a version.
type PackageInspection struct {
	CanPublish     bool            `json:"canPublish"`
	Reason         string          `json:"reason"`
	PluginID       string          `json:"pluginId"`
	Version        string          `json:"version"`
	Name           string          `json:"name"`
	Description    string          `json:"description"`
	Category       string          `json:"category"`
	SizeBytes      int64           `json:"sizeBytes"`
	MinHostVersion string          `json:"minHostVersion"`
	Platforms      []string        `json:"platforms"`
	SHA256         string          `json:"sha256"`
	Manifest       json.RawMessage `json:"manifest"`
	// HostCheck reports what the optional real-host verification concluded. It is
	// always present so a caller can tell "the host approved this" apart from
	// "no host binary was configured".
	HostCheck HostCheck `json:"hostCheck"`
}

// ErrNotFound means the resource is absent or not publicly visible.
var ErrNotFound = errors.New("resource not found")

// ErrForbidden means the authenticated identity lacks permission.
var ErrForbidden = errors.New("operation forbidden")

// ErrConflict means an immutable identity or review transition already exists.
var ErrConflict = errors.New("resource conflict")

// ErrInvalid means a request or a state transition is invalid.
var ErrInvalid = errors.New("invalid request")

// ErrReleaseRequired means the repository is a known multi-plugin monorepo and
// cannot safely infer which plugin release the author intended.
var ErrReleaseRequired = errors.New("explicit release required")

// ErrUnauthorized means the session is absent, expired or revoked.
var ErrUnauthorized = errors.New("authentication required")
