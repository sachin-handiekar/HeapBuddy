// Package api defines the JSON HTTP contract consumed by the HeapBuddy web
// frontend (frontend/src/lib/api.ts). It is a thin presentation layer over the
// existing analysis output (internal/types.FullAnalysisReport + parser stats):
// the DTOs here carry explicit camelCase json tags that match the TypeScript
// types in frontend/src/lib/mockData.ts, so the Go analysis structs never have
// to be serialized directly.
package api

// HeapReportSummary is the high-level overview shown on the report landing view.
type HeapReportSummary struct {
	ID           string `json:"id"`
	Filename     string `json:"filename"`
	SizeBytes    int64  `json:"sizeBytes"`
	CreatedAt    string `json:"createdAt"`
	TotalObjects int64  `json:"totalObjects"`
	TotalClasses int64  `json:"totalClasses"`
	// HeapUsedBytes is everything in the dump. UnreachableBytes of it are garbage
	// not yet collected; retained sizes are given as a percentage of the rest.
	HeapUsedBytes      int64  `json:"heapUsedBytes"`
	UnreachableBytes   int64  `json:"unreachableBytes"`
	UnreachableObjects int64  `json:"unreachableObjects"`
	HeapCapacityBytes  int64  `json:"heapCapacityBytes"`
	GCRoots            int64  `json:"gcRoots"`
	Threads            int    `json:"threads"`
	LeakSuspects       int    `json:"leakSuspects"`
	JVMVersion         string `json:"jvmVersion"`
	WastedBytes        int64  `json:"wastedBytes"`
	// ObjectLayout names the JVM object layout shallow sizes were computed with.
	ObjectLayout string `json:"objectLayout"`
	// Warnings explains why results may be incomplete; empty for a clean dump.
	Warnings []string `json:"warnings"`
}

// HistogramEntry is one row of the class histogram.
type HistogramEntry struct {
	ClassName     string `json:"className"`
	Instances     int64  `json:"instances"`
	ShallowBytes  int64  `json:"shallowBytes"`
	RetainedBytes int64  `json:"retainedBytes"`
}

// DominatorEntry is a class-aggregated retained-size row: what would be freed if
// every instance of the class were removed.
type DominatorEntry struct {
	ClassName     string  `json:"className"`
	RetainedBytes int64   `json:"retainedBytes"`
	ShallowBytes  int64   `json:"shallowBytes"`
	Instances     int64   `json:"instances"`
	PercentOfHeap float64 `json:"percentOfHeap"`
}

// LeakSuspect is one object, or many objects of one class, that exclusively
// keeps a large share of the heap alive according to the dominator tree.
type LeakSuspect struct {
	ID            string  `json:"id"`
	Title         string  `json:"title"`
	ClassName     string  `json:"className"`
	RetainedBytes int64   `json:"retainedBytes"`
	PercentOfHeap float64 `json:"percentOfHeap"`
	Severity      string  `json:"severity"`
	Description   string  `json:"description"`
}

// GcRootStep is one hop in a GC-root reference chain.
type GcRootStep struct {
	Label     string `json:"label"`
	ClassName string `json:"className"`
	Kind      string `json:"kind"`
	Detail    string `json:"detail,omitempty"`
	// IdentityHash identifies the object, or the class if the step is one.
	IdentityHash string `json:"identityHash,omitempty"`
}

// LeakSuspectDetail is the expanded leak card shown on the Leak Suspects tab.
// RootChain leads from a GC root to the accumulation point, which IdentityHash
// identifies.
type LeakSuspectDetail struct {
	LeakSuspect
	Problem           string       `json:"problem"`
	AccumulationPoint string       `json:"accumulationPoint"`
	IdentityHash      string       `json:"identityHash"`
	RootChain         []GcRootStep `json:"rootChain"`
	Recommendation    string       `json:"recommendation"`
}

// LocalVariable is an object that a thread's stack refers to.
type LocalVariable struct {
	ID            string `json:"id"`
	ClassName     string `json:"className"`
	RetainedBytes int64  `json:"retainedBytes"`
}

// StackFrame is one frame of a thread's stack. Line is <= 0 if there is no line
// number: -1 unknown, -2 compiled method, -3 native method.
type StackFrame struct {
	ClassName string          `json:"className"`
	Method    string          `json:"method"`
	Source    string          `json:"source"`
	Line      int             `json:"line"`
	Locals    []LocalVariable `json:"locals"`
}

// ThreadEntry is a live thread; its frames are listed innermost first. Locals are
// references of its stack that belong to no known frame.
type ThreadEntry struct {
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	ClassName     string          `json:"className"`
	RetainedBytes int64           `json:"retainedBytes"`
	PercentOfHeap float64         `json:"percentOfHeap"`
	Frames        []StackFrame    `json:"frames"`
	Locals        []LocalVariable `json:"locals"`
}

// ThreadsView is the response of GET /api/reports/:id/threads: the threads that
// retain the most, and how many there are.
type ThreadsView struct {
	Total   int           `json:"total"`
	Threads []ThreadEntry `json:"threads"`
}

// ClassLoaderEntry is a class loader that has defined classes. Leak is why it
// looks leaked ("stopped", "duplicate"), or ""; if set, Path is the reference
// chain from a GC root that keeps it loaded.
type ClassLoaderEntry struct {
	ID               string       `json:"id"` // "" for the bootstrap loader
	ClassName        string       `json:"className"`
	Name             string       `json:"name"`
	ParentID         string       `json:"parentId"`
	Classes          int          `json:"classes"`
	Instances        int64        `json:"instances"`
	InstanceBytes    int64        `json:"instanceBytes"`
	RetainedBytes    int64        `json:"retainedBytes"`
	PercentOfHeap    float64      `json:"percentOfHeap"`
	DuplicateClasses int          `json:"duplicateClasses"`
	Siblings         int          `json:"siblings"`
	State            string       `json:"state"`
	Leak             string       `json:"leak"`
	Path             []GcRootStep `json:"path"`
}

// ClassLoadersView is the response of GET /api/reports/:id/classloaders. Loaders
// that look leaked come first, then by retained size.
type ClassLoadersView struct {
	Total   int                `json:"total"`
	Leaked  int                `json:"leaked"`
	Loaders []ClassLoaderEntry `json:"loaders"`
}

// Features advertises which report sections the backend can actually serve, so
// the frontend can show "not yet available" instead of silently rendering mock
// data for engines that aren't built. All true in the frontend's offline mock
// mode; the real backend sets the unimplemented ones to false.
type Features struct {
	Leaks           bool `json:"leaks"`
	DominatorTree   bool `json:"dominatorTree"`
	ObjectInspector bool `json:"objectInspector"`
	OQL             bool `json:"oql"`
}

// ClassBreakdownEntry feeds the "where memory goes" chart.
type ClassBreakdownEntry struct {
	ClassName     string `json:"className"`
	RetainedBytes int64  `json:"retainedBytes"`
}

// WastedCategory is one summary card on the Wasted Memory view.
type WastedCategory struct {
	Kind        string `json:"kind"`
	Title       string `json:"title"`
	Description string `json:"description"`
	WastedBytes int64  `json:"wastedBytes"`
	Count       int    `json:"count"`
}

// HeapReport is the aggregate document returned by GET /api/report/:id.
type HeapReport struct {
	Summary        HeapReportSummary     `json:"summary"`
	Dominators     []DominatorEntry      `json:"dominators"`
	Histogram      []HistogramEntry      `json:"histogram"`
	LeakSuspects   []LeakSuspect         `json:"leakSuspects"`
	ClassBreakdown []ClassBreakdownEntry `json:"classBreakdown"`
	Wasted         []WastedCategory      `json:"wasted"`
	Features       Features              `json:"features"`
}

// --- Wasted Memory detail (GET /api/reports/:id/wasted) ---

type DuplicateStringEntry struct {
	Value       string `json:"value"`
	Count       int    `json:"count"`
	WastedBytes int64  `json:"wastedBytes"`
}

type DuplicateArrayEntry struct {
	Preview     string `json:"preview"`
	Type        string `json:"type"`
	Length      int    `json:"length"`
	Count       int    `json:"count"`
	WastedBytes int64  `json:"wastedBytes"`
}

type InefficientCollectionEntry struct {
	ClassName   string `json:"className"`
	Pattern     string `json:"pattern"`
	Count       int    `json:"count"`
	WastedBytes int64  `json:"wastedBytes"`
}

// SparseArrayEntry totals the mostly empty arrays of one type. LargestID is the
// biggest of them, for the inspector.
type SparseArrayEntry struct {
	Type         string `json:"type"`
	Count        int64  `json:"count"`
	LargestID    string `json:"largestId"`
	LargestBytes int64  `json:"largestBytes"`
	WastedBytes  int64  `json:"wastedBytes"`
}

type BoxedNumberEntry struct {
	Type         string `json:"type"`
	SampleValues string `json:"sampleValues"`
	Count        int    `json:"count"`
	WastedBytes  int64  `json:"wastedBytes"`
}

type ObjectHeaderOverheadEntry struct {
	ClassName   string `json:"className"`
	Instances   int64  `json:"instances"`
	HeaderBytes int64  `json:"headerBytes"`
	WastedBytes int64  `json:"wastedBytes"`
}

// WastedDetail is the detailed breakdown backing the Wasted Memory tables.
type WastedDetail struct {
	DuplicateStrings       []DuplicateStringEntry       `json:"duplicateStrings"`
	DuplicateArrays        []DuplicateArrayEntry        `json:"duplicateArrays"`
	SparseArrays           []SparseArrayEntry           `json:"sparseArrays"`
	InefficientCollections []InefficientCollectionEntry `json:"inefficientCollections"`
	BoxedNumbers           []BoxedNumberEntry           `json:"boxedNumbers"`
	ObjectHeaderOverhead   []ObjectHeaderOverheadEntry  `json:"objectHeaderOverhead"`
}

// --- Object Inspector (GET /api/reports/:id/inspect[...]) ---

// InspectorTargetRef is the object an InspectorField points at (object-typed
// fields only).
type InspectorTargetRef struct {
	ClassName     string `json:"className"`
	IdentityHash  string `json:"identityHash"`
	ShallowBytes  int64  `json:"shallowBytes"`
	RetainedBytes int64  `json:"retainedBytes"`
}

// InspectorField is one member (or static) variable row. The parser retains only
// object references, not primitive values, so Value is currently unused and only
// object-typed fields (with Target set) are listed.
type InspectorField struct {
	Name         string              `json:"name"`
	DeclaredType string              `json:"declaredType"`
	Value        string              `json:"value,omitempty"`
	IsStatic     bool                `json:"isStatic,omitempty"`
	Target       *InspectorTargetRef `json:"target,omitempty"`
}

// InspectorRefNode is one node in the incoming/outgoing reference trees. ID is
// the object's hex id, used to lazily fetch that node's own children.
type InspectorRefNode struct {
	ID            string `json:"id"`
	Label         string `json:"label"`
	ClassName     string `json:"className"`
	IdentityHash  string `json:"identityHash"`
	ShallowBytes  int64  `json:"shallowBytes"`
	RetainedBytes int64  `json:"retainedBytes"`
	ChildCount    int    `json:"childCount"`
	IsRoot        bool   `json:"isRoot,omitempty"`
}

// InspectorData backs GET /api/reports/:id/inspect. Statics is always empty (the
// parser does not retain primitive static field data).
type InspectorData struct {
	ClassName     string             `json:"className"`
	IdentityHash  string             `json:"identityHash"`
	ShallowBytes  int64              `json:"shallowBytes"`
	RetainedBytes int64              `json:"retainedBytes"`
	Instances     int                `json:"instances"`
	Fields        []InspectorField   `json:"fields"`
	Statics       []InspectorField   `json:"statics"`
	Incoming      []InspectorRefNode `json:"incoming"`
	Outgoing      []InspectorRefNode `json:"outgoing"`
}

// --- Dominator Tree (GET /api/reports/:id/dominator-tree[...]) ---

// DomNode is one node in the dominator tree. ID is the object's hex id, passed
// back verbatim to fetch that node's dominator-tree children. retainedBytes is a
// true dominator-based retained size (everything this object keeps alive).
type DomNode struct {
	ID            string  `json:"id"`
	ClassName     string  `json:"className"`
	IdentityHash  string  `json:"identityHash"`
	ShallowBytes  int64   `json:"shallowBytes"`
	RetainedBytes int64   `json:"retainedBytes"`
	PercentOfHeap float64 `json:"percentOfHeap"`
	ChildCount    int     `json:"childCount"`
}

// --- OQL console (POST /api/report/:id/oql) ---

// OqlColumn is one result column. Key indexes into each row; Label is the header.
type OqlColumn struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

// OqlResult is the table returned for a query. Row values are strings or numbers.
type OqlResult struct {
	Columns   []OqlColumn      `json:"columns"`
	Rows      []map[string]any `json:"rows"`
	ElapsedMs int64            `json:"elapsedMs"`
	Total     int              `json:"total"`
}

// AnalyzeResult is the response to POST /api/analyze.
type AnalyzeResult struct {
	ID string `json:"id"`
}
