package api

import (
	"sort"

	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// Bounds on the thread and class-loader views.
const (
	maxThreads      = 1000
	maxFrames       = 200 // deeper ones are nearly always runaway recursion
	maxLocals       = 50  // per frame
	maxClassLoaders = 1000
)

func buildThreads(threads []types.ThreadInfo, totalHeap int64) *ThreadsView {
	view := &ThreadsView{Total: len(threads), Threads: []ThreadEntry{}}
	for _, t := range threads[:min(len(threads), maxThreads)] {
		e := ThreadEntry{
			ID:            hexID(t.ThreadId),
			Name:          t.ThreadName,
			ClassName:     t.ClassName,
			RetainedBytes: t.RetainedSize,
			PercentOfHeap: percent(t.RetainedSize, totalHeap),
			Frames:        []StackFrame{},
			Locals:        localVariables(t.Locals),
		}
		for _, f := range t.Frames[:min(len(t.Frames), maxFrames)] {
			e.Frames = append(e.Frames, StackFrame{
				ClassName: f.ClassName, Method: f.Method, Source: f.Source, Line: f.Line, Locals: localVariables(f.Locals),
			})
		}
		view.Threads = append(view.Threads, e)
	}
	return view
}

func localVariables(locals []types.LocalVariable) []LocalVariable {
	out := []LocalVariable{}
	for _, l := range locals[:min(len(locals), maxLocals)] {
		out = append(out, LocalVariable{ID: hexID(l.ObjectId), ClassName: l.ClassName, RetainedBytes: l.RetainedSize})
	}
	return out
}

func buildClassLoaders(loaders []types.ClassLoaderInfo, totalHeap int64) *ClassLoadersView {
	view := &ClassLoadersView{Total: len(loaders), Loaders: []ClassLoaderEntry{}}
	loaders = append([]types.ClassLoaderInfo(nil), loaders...)
	sort.SliceStable(loaders, func(i, j int) bool { return loaders[i].Leak != "" && loaders[j].Leak == "" })
	for i, l := range loaders {
		if l.Leak != "" {
			view.Leaked++
		}
		if i >= maxClassLoaders {
			continue
		}
		e := ClassLoaderEntry{
			ClassName:        l.ClassName,
			Name:             l.Name,
			Classes:          l.ClassCount,
			Instances:        l.InstanceCount,
			InstanceBytes:    l.InstanceBytes,
			RetainedBytes:    l.RetainedSize,
			PercentOfHeap:    percent(l.RetainedSize, totalHeap),
			DuplicateClasses: l.DuplicateClasses,
			Siblings:         l.Siblings,
			State:            l.State,
			Leak:             l.Leak,
			Path:             toGcRootSteps(l.Path),
		}
		if l.ObjectId != 0 {
			e.ID = hexID(l.ObjectId)
		}
		if l.ParentId != 0 {
			e.ParentID = hexID(l.ParentId)
		}
		view.Loaders = append(view.Loaders, e)
	}
	return view
}

func percent(part, whole int64) float64 {
	if whole <= 0 {
		return 0
	}
	return float64(part) / float64(whole) * 100
}
