// Package resources owns learning-resource publications and configurable taxonomy.
// Files, academic references and moderation are supplied through ports.
package resources

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/StuHelper/stuhelper-platform/policy"
)

var (
	ErrRateLimited        = errors.New("rate_limited")
	ErrInput              = errors.New("resources_invalid_input")
	ErrUnauthenticated    = errors.New("resources_authentication_required")
	ErrDenied             = errors.New("resources_permission_denied")
	ErrNotFound           = errors.New("resources_not_found")
	ErrConflict           = errors.New("resources_conflict")
	ErrReviewSuperseded   = errors.New("resource_version_superseded")
	ErrPublicationPending = errors.New("resources_publication_pending")
	ErrPublicationFailed  = errors.New("resources_publication_failed")
	ErrSensitiveContent   = errors.New("resources_sensitive_content")
	ErrUnavailable        = errors.New("resources_unavailable")
	ErrCapacity           = errors.New("resources_capacity_exceeded")
)

type Principal struct {
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
}

func (p Principal) Valid() bool {
	if p.Issuer == "" || p.Subject == "" || len(p.Issuer) > 512 || len(p.Subject) > 256 {
		return false
	}
	return utf8.ValidString(p.Issuer) && utf8.ValidString(p.Subject) && !strings.ContainsFunc(p.Issuer, unicode.IsControl) && !strings.ContainsFunc(p.Subject, unicode.IsControl)
}
func (p Principal) Key() string {
	if !p.Valid() {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString([]byte(p.Issuer)) + ":" + base64.RawURLEncoding.EncodeToString([]byte(p.Subject))
}
func ParsePrincipalKey(key string) (Principal, error) {
	if len(key) > 1100 || strings.Count(key, ":") != 1 {
		return Principal{}, ErrInput
	}
	a, b, _ := strings.Cut(key, ":")
	issuer, err1 := base64.RawURLEncoding.Strict().DecodeString(a)
	subject, err2 := base64.RawURLEncoding.Strict().DecodeString(b)
	p := Principal{Issuer: string(issuer), Subject: string(subject)}
	if err1 != nil || err2 != nil || !p.Valid() || p.Key() != key {
		return Principal{}, ErrInput
	}
	return p, nil
}

type Names map[string]string
type Value struct {
	Text   *string `json:"text,omitempty"`
	Number *int64  `json:"number,omitempty"`
	Option *string `json:"option,omitempty"`
}
type Option struct {
	ID    string `json:"id"`
	Names Names  `json:"names"`
}
type Field struct {
	Key        string   `json:"key"`
	Names      Names    `json:"names"`
	Kind       string   `json:"kind"`
	Required   bool     `json:"required"`
	Filterable bool     `json:"filterable"`
	Groupable  bool     `json:"groupable"`
	Min        *int64   `json:"min,omitempty"`
	Max        *int64   `json:"max,omitempty"`
	MaxLength  int      `json:"max_length,omitempty"`
	Options    []Option `json:"options,omitempty"`
}
type Category struct {
	ID       string  `json:"id"`
	Revision int64   `json:"revision"`
	Names    Names   `json:"names"`
	Enabled  bool    `json:"enabled"`
	Order    int     `json:"order"`
	Fields   []Field `json:"fields"`
	GroupBy  string  `json:"group_by"`
}
type CategoryWrite struct {
	Revision int64   `json:"revision"`
	Names    Names   `json:"names"`
	Enabled  bool    `json:"enabled"`
	Order    int     `json:"order"`
	Fields   []Field `json:"fields"`
	GroupBy  string  `json:"group_by"`
}
type CategoryPage struct {
	Items      []Category `json:"items"`
	NextCursor string     `json:"next_cursor"`
}
type Associations struct {
	SchoolID   string `json:"school_id"`
	CourseID   string `json:"course_id,omitempty"`
	TermID     string `json:"term_id,omitempty"`
	OfferingID string `json:"offering_id,omitempty"`
	TeacherID  string `json:"teacher_id,omitempty"`
}
type Consent struct {
	Accepted   bool   `json:"accepted"`
	Version    string `json:"version"`
	Digest     string `json:"digest"`
	DocumentID string `json:"document_id,omitempty"`
}
type Origin struct {
	Kind               string   `json:"kind"`
	Source             string   `json:"source,omitempty"`
	Author             string   `json:"author,omitempty"`
	License            string   `json:"license,omitempty"`
	Consent            *Consent `json:"consent,omitempty"`
	VerifiedInstructor bool     `json:"verified_instructor,omitempty"`
}
type Metadata struct {
	Title            string           `json:"title"`
	Description      string           `json:"description"`
	Tags             []string         `json:"tags"`
	CategoryID       string           `json:"category_id"`
	CategoryRevision int64            `json:"category_revision"`
	Attributes       map[string]Value `json:"attributes"`
	Associations     Associations     `json:"associations"`
	Access           string           `json:"access"`
	Origin           Origin           `json:"origin"`
	DirectoryID      string           `json:"directory_id,omitempty"`
}
type DraftWrite struct {
	Revision       int64    `json:"revision"`
	Metadata       Metadata `json:"metadata"`
	MediaVersionID string   `json:"media_version_id,omitempty"`
	Submit         bool     `json:"submit,omitempty"`
}
type DeleteReceipt struct {
	ID      string `json:"id"`
	Deleted bool   `json:"deleted"`
}
type FileLink struct {
	Revision       int64  `json:"revision"`
	MediaVersionID string `json:"media_version_id"`
}
type FileSet struct {
	Revision        int64    `json:"revision"`
	MediaVersionIDs []string `json:"media_version_ids"`
	Submit          bool     `json:"submit,omitempty"`
}
type Command struct {
	Revision int64 `json:"revision"`
}
type File struct {
	VersionID   string `json:"version_id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
}
type Version struct {
	ID                 string     `json:"id"`
	Number             int64      `json:"number"`
	Metadata           Metadata   `json:"metadata"`
	Category           Category   `json:"category"`
	File               *File      `json:"file,omitempty"`
	Files              []File     `json:"files,omitempty"`
	State              string     `json:"state"`
	DecisionReason     string     `json:"decision_reason,omitempty"`
	SubmittedAt        *time.Time `json:"submitted_at,omitempty"`
	VerifiedInstructor bool       `json:"verified_instructor,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
}
type DuplicateResource struct {
	ID         string    `json:"id"`
	VersionID  string    `json:"version_id"`
	Title      string    `json:"title"`
	CategoryID string    `json:"category_id"`
	Access     string    `json:"access"`
	Filename   string    `json:"filename"`
	Size       int64     `json:"size"`
	Owned      bool      `json:"owned"`
	CreatedAt  time.Time `json:"created_at"`
}
type DuplicateResourceList struct {
	Items []DuplicateResource `json:"items"`
}

// Record and VersionRecord are private repository/port models, never HTTP DTOs.
type Record struct {
	ClosedUploader string    `json:"closed_uploader,omitempty"`
	BrowseAt       time.Time `json:"-"`
	ID             string
	Owner          Principal
	SchoolID       string
	Revision       int64
	State          string
	ActiveID       string
	ProposalID     string
	NextVersion    int64
	CreatedAt      time.Time
}
type VersionRecord struct {
	RestoreRevision         int64
	ReviewRevision          int64
	Version                 Version
	ResourceID              string
	FileOwner               Principal
	ReferenceID             string
	FileReferences          map[string]string `json:",omitempty"`
	RetainAttachments       bool              `json:",omitempty"`
	ModerationTaskID        string
	DecisionID              string
	DecisionRevision        int64
	PublicationOutcome      string `json:",omitempty"`
	DecisionRetryGeneration int64  `json:",omitempty"`
}
type Resource struct {
	ClosedUploader        string   `json:"closed_uploader,omitempty"`
	AvailableMethods      []string `json:"available_methods,omitempty"`
	UnlockReason          string   `json:"unlock_reason,omitempty"`
	MissingConditions     []string `json:"missing_conditions,omitempty"`
	UnavailableConditions []string `json:"unavailable_conditions,omitempty"`
	RuleVersion           string   `json:"rule_version,omitempty"`
	OperationState        string   `json:"operation_state,omitempty"`
	OperationErrorCode    string   `json:"operation_error_code,omitempty"`
	ID                    string   `json:"id"`
	Revision              int64    `json:"revision"`
	State                 string   `json:"state"`
	Current               *Version `json:"current,omitempty"`
	Proposal              *Version `json:"proposal,omitempty"`
	DownloadAllowed       bool     `json:"download_allowed"`
	AccessReason          string   `json:"access_reason"`
	Owned                 bool     `json:"owned"`
}
type Page struct {
	Items      []Resource `json:"items"`
	NextCursor string     `json:"next_cursor"`
	Total      int64      `json:"total"`
}
type Filter struct {
	SchoolID, CourseID, CategoryID, DirectoryID, Query, After, OwnerKey string
	State, ProposalState, TeacherID, TermID, Tag, Access                string
	EntitledKey, Sort, FileType, CursorID                               string
	CursorTime, EntitledNow                                             *time.Time
	CourseIDs, AllowedSchools                                           []string
	Attributes                                                          map[string]Value
	Limit                                                               int
	IncludeUnpublished, FailedOnly                                      bool
}
type AdminDecision struct {
	ID        string `json:"id"`
	Revision  int64  `json:"revision"`
	VersionID string `json:"version_id"`
	Action    string `json:"action"`
}

// Decision is a trusted moderation delivery, including feedback from historical tasks.
type Decision struct {
	ID                 string    `json:"id"`
	Revision           int64     `json:"revision"`
	VersionID          string    `json:"version_id"`
	Action             string    `json:"action"`
	Reason             string    `json:"reason"`
	PreviousDecisionID string    `json:"-"`
	RetryGeneration    int64     `json:"-"`
	RetryActor         Principal `json:"-"`
}
type StateChange struct {
	Revision int64  `json:"revision"`
	State    string `json:"state"`
}
type Request struct {
	PreviousTaskID string   `json:"previous_task_id,omitempty"`
	Kind           string   `json:"kind"`
	Category       string   `json:"category,omitempty"`
	Reason         string   `json:"reason"`
	Contact        string   `json:"contact,omitempty"`
	Evidence       []string `json:"evidence,omitempty"`
}
type RequestReceipt struct {
	ResourceTitle  string    `json:"resource_title,omitempty"`
	TaskID         string    `json:"task_id,omitempty"`
	ResourceID     string    `json:"resource_id,omitempty"`
	Kind           string    `json:"kind,omitempty"`
	Category       string    `json:"category,omitempty"`
	DecisionReason string    `json:"decision_reason,omitempty"`
	CanAppeal      bool      `json:"can_appeal"`
	ID             string    `json:"id"`
	State          string    `json:"state"`
	CreatedAt      time.Time `json:"created_at"`
}
type RequestPage struct {
	Items      []RequestReceipt `json:"items"`
	NextCursor string           `json:"next_cursor"`
}
type RequestRecord struct {
	Receipt    RequestReceipt
	ResourceID string
	VersionID  string
	Reporter   Principal
	Request    Request
	ExternalID string
}
type Grant struct {
	SubjectLabel   string     `json:"subject_label,omitempty"`
	SubjectShortID string     `json:"subject_short_id,omitempty"`
	SubjectKey     string     `json:"subject_key"`
	ID             string     `json:"id"`
	Revision       int64      `json:"revision"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
	Revoked        bool       `json:"revoked"`
}
type GrantWrite struct {
	Revision   int64      `json:"revision"`
	SubjectKey string     `json:"subject_key"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	Revoked    bool       `json:"revoked"`
}
type GrantRecord struct {
	Grant                  Grant
	ResourceID, SubjectKey string
}
type GrantPage struct {
	Items      []Grant `json:"items"`
	NextCursor string  `json:"next_cursor"`
}
type Directory struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	SchoolID string `json:"school_id"`
	CourseID string `json:"course_id,omitempty"`
	ParentID string `json:"parent_id,omitempty"`
	Names    Names  `json:"names"`
	Enabled  bool   `json:"enabled"`
}
type DirectoryWrite struct {
	Revision int64  `json:"revision"`
	SchoolID string `json:"school_id"`
	CourseID string `json:"course_id,omitempty"`
	ParentID string `json:"parent_id,omitempty"`
	Names    Names  `json:"names"`
	Enabled  bool   `json:"enabled"`
}
type DirectoryPage struct {
	Items      []Directory `json:"items"`
	NextCursor string      `json:"next_cursor"`
}
type PackageRequest struct {
	ResourceIDs []string `json:"resource_ids,omitempty"`
	DirectoryID string   `json:"directory_id,omitempty"`
}
type PackagePart struct {
	Number int    `json:"number"`
	Files  []File `json:"files"`
	Bytes  int64  `json:"bytes"`
}
type Package struct {
	ID        string        `json:"id"`
	Parts     []PackagePart `json:"parts"`
	ExpiresAt time.Time     `json:"expires_at"`
}
type Selection struct {
	ResourceID, VersionID, ReferenceID string
	File                               File
}
type PackageRecord struct {
	Package    Package
	Owner      Principal
	Selections [][]Selection
}
type Terms struct {
	Version    string `json:"version"`
	Digest     string `json:"digest"`
	URL        string `json:"url"`
	DocumentID string `json:"document_id,omitempty"`
}
type Capabilities struct {
	UploadProfiles    []UploadProfile `json:"upload_profiles"`
	Terms             Terms           `json:"terms"`
	AllowedTypes      []string        `json:"allowed_types"`
	MaxFileSize       int64           `json:"max_file_size"`
	MaxResourceFiles  int             `json:"max_resource_files,omitempty"`
	MaxPackageBytes   int64           `json:"max_package_bytes"`
	MaxPackageFiles   int             `json:"max_package_files"`
	PurchaseAvailable bool            `json:"purchase_available"`
}

// Authority supplies current action eligibility and administration scope. Upload
// and download decisions include the configured campus/phone facts. Missing facts
// return unavailable; a permission grant cannot silently stand in for a fact.
// Global administration (taxonomy.manage, coverage.manage) and instance-wide
// admission pre-checks pass an empty scope (""); school-owned resources,
// directories and coverage rules pass their concrete school_id.
type Authority interface {
	Check(context.Context, Principal, string, string) error
}
type Catalog interface {
	Validate(context.Context, Associations) error
}

// InstructorCatalog is an optional Catalog extension confirming that Principal
// holds a verified instructor binding for the specified school and course.
type InstructorCatalog interface {
	VerifyCourseInstructor(context.Context, Principal, Associations) error
}
type FileEvidence struct {
	File                            File
	Owner                           Principal
	Module, State, Access, SchoolID string
}
type Publication struct {
	ResourceID, VersionID, MediaVersionID, OperationID, Access string
	Owner                                                      Principal
}
type ByteRange struct {
	Offset int64
	Length int64
}
type Files interface {
	Inspect(context.Context, Principal, string) (FileEvidence, error)
	Publish(context.Context, Publication) (reference string, ready bool, err error)
	Release(context.Context, string, string) error
	RetirePublication(context.Context, Publication, string) error
	Download(context.Context, Principal, string, io.Writer) error
	Archive(context.Context, Principal, []Selection, io.Writer) error
	ReviewDownload(context.Context, Principal, string, string, io.Writer) error
}

// ArchiveAdmissionPolicy is an optional Files extension that provides the
// current Media limits per part when admitting new download packages.
type ArchiveAdmissionPolicy interface {
	ArchiveAdmissionLimits(context.Context) (files int, bytes int64, err error)
}

// RangeFiles is an optional Files extension for direct byte-range delivery.
type RangeFiles interface {
	DownloadRange(context.Context, Principal, string, ByteRange, io.Writer) error
}
type ReviewSubmission struct {
	SubmittedRevision                                   int64
	ResourceID, VersionID, SchoolID, Title, Description string
	Revision                                            int64
}
type ReviewWithdrawal struct {
	VersionID, SchoolID string
	Owner               Principal
	SubmittedRevision   int64
}
type RequestDelivery struct {
	VersionID, ReceiptID string
	Reporter             Principal
	Request              Request
}
type Moderation interface {
	Check(ctx context.Context, school, title, description string) (blocked bool, err error)
	Status(context.Context, Principal, string) (RequestStatus, error)
	Submit(context.Context, string, ReviewSubmission) (string, error)
	Withdraw(context.Context, string, ReviewWithdrawal) error
	Request(context.Context, string, RequestDelivery) (string, error)
}
type RequestStatus struct {
	State, Reason string
	CanAppeal     bool
}
type UploadProfile struct {
	SchoolID string `json:"school_id"`
	Access   string `json:"access"`
	Purpose  string `json:"purpose"`
}

type Entitlement struct {
	Purchased bool
	Member    bool
}

// GrantSubject carries current public profile labels for an already authorized grant.
type GrantSubject struct {
	Label, ShortID string
}

type GrantSubjectDirectory interface {
	GrantSubjects(context.Context, Principal, string, []Principal) (map[Principal]GrantSubject, error)
}

type Dependencies struct {
	GrantSubjects GrantSubjectDirectory
	Authority     Authority
	Catalog       Catalog
	Files         Files
	Moderation    Moderation
	TermsSource   TermsSource
	Policies      *policy.Store
}
type Config struct {
	UploadPolicyLimits                                                                      UploadPolicyLimits
	UploadProfiles                                                                          []UploadProfile
	UploadPurposeAlternates                                                                 []UploadProfile
	Clock                                                                                   func() time.Time
	Terms                                                                                   Terms
	AllowedTypes                                                                            []string
	MaxFileSize, MaxPackageBytes                                                            int64
	MaxPackageFiles, MaxPackageParts, MaxDirectoryDepth, MaxRecords, MaxOperations, MaxJobs int
	OperationTimeout, PackageTTL, Lease                                                     time.Duration
	MaxAttempts                                                                             int
}
type Replay struct {
	Key, Digest string
	Result      json.RawMessage
}
type Event struct {
	ID, Type, ResourceID, SchoolID, Actor string
	Revision                              int64
	Time                                  time.Time
}
type Job struct {
	CompletedAt                                                                      *time.Time `json:",omitempty"`
	ID, Kind, ResourceID, VersionID, RequestID, ReferenceID, State, Owner, ErrorCode string
	Generation                                                                       int64
	Attempts                                                                         int
	LeaseUntil, AvailableAt                                                          time.Time
}

type OperationalStats struct {
	Records                int           `json:"records"`
	MaxRecords             int           `json:"max_records,omitempty"`
	RecordUtilization      float64       `json:"record_utilization,omitempty"`
	Operations             int           `json:"operations"`
	MaxOperations          int           `json:"max_operations,omitempty"`
	OperationUtilization   float64       `json:"operation_utilization,omitempty"`
	ActiveJobs             int           `json:"active_jobs"`
	MaxJobs                int           `json:"max_jobs,omitempty"`
	JobUtilization         float64       `json:"job_utilization,omitempty"`
	PendingJobs            int           `json:"pending_jobs"`
	WorkingJobs            int           `json:"working_jobs"`
	FailedJobs             int           `json:"failed_jobs"`
	DoneJobs               int           `json:"done_jobs"`
	PendingOutboxEvents    int           `json:"pending_outbox"`
	OldestPendingOutboxAt  *time.Time    `json:"oldest_pending_outbox_at,omitempty"`
	OldestPendingOutboxAge time.Duration `json:"oldest_pending_outbox_age,omitempty"`
}

type OperationalReader interface {
	Ready(context.Context) error
	OperationalStats(context.Context, time.Time) (OperationalStats, error)
}

type Repository interface {
	ListCursorKey(context.Context) ([]byte, error)
	Transaction(context.Context, func(Transaction) error) error
	Claim(context.Context, string, time.Time, time.Duration) (Job, error)
}
type Transaction interface {
	UploadPurpose(string, string) (UploadPurposeUpdate, error)
	SaveUploadPurpose(string, string, UploadPurposeUpdate) error
	UploadPolicy() (UploadPolicy, error)
	SaveUploadPolicy(UploadPolicy) error
	RetainsSource(mediaVersionID string) (bool, error)
	FailedCleanupJob(resourceID string) (Job, error)
	Coverage(string) (Coverage, error)
	SaveCoverage(Coverage) error
	Purchase(string) (PurchaseSource, error)
	SavePurchase(PurchaseSource) error
	Membership(string, string) (Membership, error)
	SaveMembership(Membership) error
	RecordInbox(eventID, aggregateKey string, revision int64) (duplicate bool, stale bool, err error)
	Envelope(Envelope) error
	Rights(string, string, string, string, string, time.Time) (Entitlement, error)
	DiscoveryCurrent([]string) ([]DiscoveryDocument, error)
	CloseOwner(Principal, string) error
	OwnedReferences(Principal, []string) ([]string, error)
	Lock(string) error
	Category(string, int64) (Category, error)
	SaveCategory(Category) error
	Categories(int, string, bool) ([]Category, error)
	Record(string) (Record, error)
	SaveRecord(Record) error
	Version(string) (VersionRecord, error)
	SaveVersion(VersionRecord) error
	List(Filter) ([]Record, error)
	Counts() (records, operations, jobs int, err error)
	Replay(string) (Replay, error)
	SaveReplay(Replay) error
	Grant(string, string) (GrantRecord, error)
	GrantByID(string) (GrantRecord, error)
	Grants(string, int, string) ([]GrantRecord, error)
	SaveGrant(GrantRecord) error
	Directory(string) (Directory, error)
	SaveDirectory(Directory) error
	Directories(string, string, string, int, string) ([]Directory, error)
	Package(string) (PackageRecord, error)
	SavePackage(PackageRecord) error
	Request(string) (RequestRecord, error)
	Requests(Principal, int, string) ([]RequestRecord, error)
	RequestScopes(Principal, []string) (map[string]string, error)
	SaveRequest(RequestRecord) error
	Job(string) (Job, error)
	SaveJob(Job) error
	Event(Event) error
}
