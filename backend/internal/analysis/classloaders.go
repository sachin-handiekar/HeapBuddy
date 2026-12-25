package analysis

import (
	"sort"
	"strings"

	"github.com/sachin-handiekar/HeapBuddy/internal/heap"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// classLoaders returns, per class index, the node of the class's defining loader,
// or -1 for the bootstrap loader and for classes missing from the dump.
func (g *ReferenceGraph) classLoaders() []int32 {
	out := make([]int32, len(g.classNode))
	for c, i := range g.classNode {
		out[c] = -1
		if i < 0 {
			continue
		}
		for e := g.outOff[i]; e < g.outOff[i+1]; e++ {
			if l := g.outLabel[e]; l >= 0 && g.labels[l] == heap.LabelLoader {
				out[c] = max(g.outNode[e], -1)
			}
		}
	}
	return out
}

// field returns the id of the object that a field of id refers to, or 0.
func (g *ReferenceGraph) field(id uint64, name string) uint64 {
	i, ok := g.nodeIndex(id)
	if !ok {
		return 0
	}
	for e := g.outOff[i]; e < g.outOff[i+1]; e++ {
		if l := g.outLabel[e]; l >= 0 && g.labels[l] == name {
			return g.targetID(e)
		}
	}
	return 0
}

// AnalyzeClassLoaders lists the class loaders that have defined classes, by
// retained size, and picks out the ones that look leaked. An application that is
// redeployed gets a new class loader; the old one, with all its classes and
// static data, stays in memory if anything still refers to a single object of it.
// Two signs give that away:
//
//   - "stopped": Tomcat has stopped the web application the loader belongs to.
//   - "duplicate": at least half of its classes have also been defined by another
//     loader of the same type. One of the loaders is presumably current, but the
//     dump doesn't say which; and running an application twice looks the same.
func (a *MemoryAnalyzer) AnalyzeClassLoaders() []types.ClassLoaderInfo {
	g := a.graph()
	dt := a.Dominators()

	loaderOf := g.classLoaders()
	byLoader := make(map[int32][]int) // loader node -> class indices
	for c, i := range g.classNode {
		if i >= 0 {
			byLoader[loaderOf[c]] = append(byLoader[loaderOf[c]], c)
		}
	}

	// Per loader type and class name: how many loaders define it.
	type key struct{ loaderType, class string }
	defined := make(map[key]int)
	loadersOfType := make(map[string]int)
	for l, classes := range byLoader {
		if l < 0 {
			continue
		}
		loadersOfType[g.classNameAt(l)]++
		for _, c := range classes {
			defined[key{g.classNameAt(l), g.classNames[c]}]++
		}
	}

	out := make([]types.ClassLoaderInfo, 0, len(byLoader))
	for l, classes := range byLoader {
		info := types.ClassLoaderInfo{ClassName: "<bootstrap>", ClassCount: len(classes)}
		for _, c := range classes {
			ci := a.heap.Classes[g.classIDs[c]]
			info.InstanceCount += int64(ci.InstanceCount)
			info.InstanceBytes += ci.InstanceSize + ci.ArrayBytes
		}
		if l >= 0 {
			id := g.ids[l]
			info.ObjectId = id
			info.ClassName = g.classNameAt(l)
			info.Name, _ = g.StringValue(g.field(id, "name"))
			info.ParentId = g.field(id, "parent")
			info.RetainedSize = dt.Retained(id)
			info.Siblings = loadersOfType[info.ClassName] - 1
			for _, c := range classes {
				if defined[key{info.ClassName, g.classNames[c]}] > 1 {
					info.DuplicateClasses++
				}
			}
			info.State = g.tomcatState(id)
			switch {
			case strings.HasPrefix(info.State, "STOP") || strings.HasPrefix(info.State, "DESTROY") || info.State == "FAILED":
				info.Leak = "stopped"
			case info.DuplicateClasses*2 >= info.ClassCount && info.State != "STARTED":
				info.Leak = "duplicate"
			}
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool {
		x, y := &out[i], &out[j]
		if x.RetainedSize != y.RetainedSize {
			return x.RetainedSize > y.RetainedSize
		}
		return x.ObjectId < y.ObjectId
	})

	var leaked []int
	var nodes []int32
	for i := range out {
		if out[i].Leak != "" {
			n, _ := g.nodeIndex(out[i].ObjectId)
			leaked, nodes = append(leaked, i), append(nodes, n)
		}
	}
	if len(leaked) > 0 {
		for k, path := range g.pathsFromRoots(nodes) {
			out[leaked[k]].Path = path
		}
	}
	return out
}

// tomcatState returns the name of the LifecycleState constant in the state field
// of Tomcat's WebappClassLoaderBase, or "" for other loaders.
func (g *ReferenceGraph) tomcatState(loader uint64) string {
	state := g.field(loader, "state")
	if state == 0 || g.ClassName(state) != "org.apache.catalina.LifecycleState" {
		return ""
	}
	name, _ := g.StringValue(g.field(state, "name"))
	return name
}
