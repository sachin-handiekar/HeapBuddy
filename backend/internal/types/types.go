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
	// Frames is the stack when the dump was taken, innermost frame first. Locals
	// are references held by the thread's stack outside any known frame.
	Frames []StackFrame
	Locals []LocalVariable
}

// StackFrame is a frame of a thread's stack.
type StackFrame struct {
	ClassName string // dotted
	Method    string
	Source    string // file name, or ""
	Line      int    // <= 0: unknown (-1), compiled (-2) or native (-3) method
	Locals    []LocalVariable
}

// LocalVariable is an object that a stack frame refers to. HPROF doesn't record
// variable names.
type LocalVariable struct {
	ObjectId     uint64
	ClassName    string
	RetainedSize int64
}

// ClassLoaderInfo describes a class loader that has defined classes.
type ClassLoaderInfo struct {
	ObjectId      uint64 // 0 for the bootstrap loader
	ClassName     string
	Name          string // the loader's name field, or ""
	ParentId      uint64
	ClassCount    int
	InstanceCount int64 // instances of its classes
	InstanceBytes int64
	RetainedSize  int64 // everything freed if the loader were unloaded
	// DuplicateClasses counts its classes that another loader of the same type
	// has defined too; Siblings is the number of those loaders.
	DuplicateClasses int
	Siblings         int
	// State is the lifecycle state of a Tomcat web application loader.
	State string
	// Leak says why the loader looks leaked: "stopped", "duplicate" or "".
	Leak string
	// Path is why it is still loaded: a chain from a GC root. Only for Leak.
	Path []ChainStep
}

// ChainStep is one node in a retention chain, ordered root -> leaf. Field is the
// field by which this node holds the next step; it is empty for the leaf. IsRoot
// marks the top of the chain (a GC root, or the highest node reached before the
// search bounds were hit).
type ChainStep struct {
	ObjectID  uint64
	ClassName string // dotted (java.lang.String)
	IsClass   bool   // the node is the class itself, not an instance
	Field     string
	IsRoot    bool
	RootType  string // GC-root type label when IsRoot and it is a tagged root; else ""
}

// RetentionChain represents a chain of object references
type RetentionChain struct {
	TargetObjectId uint64
	Path           []Reference
	TotalSize      int64
	Description    string
}
