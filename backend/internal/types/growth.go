package types

// Snapshot is the live heap by class; see analysis.DominatorTree.Snapshot.
type Snapshot struct {
	Classes map[string]ClassTotals
	Owners  []*Owner
}

// ClassTotals counts the live instances of a class and their shallow size.
type ClassTotals struct {
	Instances int64
	Bytes     int64
}

// OwnerKey says which objects are one group: the instances of a class, or the
// class itself (IsClass), which holds what its static fields refer to.
type OwnerKey struct {
	ClassName string `json:"className"`
	IsClass   bool   `json:"isClass"`
}

// Owner is a group of objects, what they retain, and the groups they retain.
type Owner struct {
	Key      OwnerKey
	Count    int64
	Bytes    int64
	Children []*Owner
}

// HeapGrowth is the difference between the live heaps of two dumps.
type HeapGrowth struct {
	BaseBytes      int64 `json:"baseBytes"`
	CurrentBytes   int64 `json:"currentBytes"`
	BaseObjects    int64 `json:"baseObjects"`
	CurrentObjects int64 `json:"currentObjects"`

	Owners  []OwnerGrowth `json:"owners"`
	Classes []ClassGrowth `json:"classes"`
}

// ClassGrowth is a class whose live instances changed, with their shallow size.
type ClassGrowth struct {
	ClassName        string `json:"className"`
	BaseInstances    int64  `json:"baseInstances"`
	CurrentInstances int64  `json:"currentInstances"`
	BaseBytes        int64  `json:"baseBytes"`
	CurrentBytes     int64  `json:"currentBytes"`
}

// OwnerStep is a group of objects in both dumps, with what it retains.
type OwnerStep struct {
	OwnerKey
	BaseCount    int64 `json:"baseCount"`
	CurrentCount int64 `json:"currentCount"`
	BaseBytes    int64 `json:"baseBytes"`
	CurrentBytes int64 `json:"currentBytes"`
}

// OwnerGrowth is an owner whose retained size changed. Path leads from it down to
// where most of the growth is.
type OwnerGrowth struct {
	OwnerStep
	Path []OwnerStep `json:"path"`
}
