package types

// ClassInfo holds information about a Java class in the heap dump
type ClassInfo struct {
	ClassId           uint64
	SuperClassId      uint64
	ClassName         string
	InstanceCount     uint32
	InstanceSize      int64
	TotalShallowSize  int64
	TotalRetainedSize int64
	ArrayBytes        int64
	ArrayLength       int
	IsArray           bool
	LoaderClass       uint64
}

// Reference represents a reference between objects in the heap
type Reference struct {
	SourceId uint64
	TargetId uint64
	RefType  string
}

// ThreadInfo describes one live thread and the memory only it keeps alive.
type ThreadInfo struct {
	ThreadId     uint64
	ThreadName   string
	ClassName    string
	RetainedSize int64
}

// RetentionChain represents a chain of object references
type RetentionChain struct {
	TargetObjectId uint64
	Path           []Reference
	TotalSize      int64
	Description    string
}
