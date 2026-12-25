package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sachin-handiekar/HeapBuddy/internal/analysis"
	"github.com/sachin-handiekar/HeapBuddy/internal/pipeline"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

var (
	analyzeCollections  bool
	analyzeThreads      bool
	analyzeClassLoaders bool
	maxChainLength      int
	debug               bool
	generateJSON        bool
	maxClasses          int
	maxDuplicates       int
	analyzeTempDir      string
)

// logf writes progress/diagnostic messages to stderr so that stdout carries
// only report output (important for --json piping and scripting).
func logf(format string, args ...interface{}) {
	fmt.Fprintf(os.Stderr, format, args...)
}

func formatCount(count float64) string {
	switch {
	case count >= 1e9:
		return fmt.Sprintf("%.1fB", count/1e9)
	case count >= 1e6:
		return fmt.Sprintf("%.1fM", count/1e6)
	case count >= 1e3:
		return fmt.Sprintf("%.1fK", count/1e3)
	}
	return fmt.Sprintf("%.0f", count)
}

func formatBytes(count int64) string {
	switch {
	case count >= 1e9:
		return fmt.Sprintf("%.1fGB", float64(count)/1e9)
	case count >= 1e6:
		return fmt.Sprintf("%.1fMB", float64(count)/1e6)
	case count >= 1e3:
		return fmt.Sprintf("%.1fKB", float64(count)/1e3)
	}
	return fmt.Sprintf("%dB", count)
}

var analyzeCmd = &cobra.Command{
	Use:   "analyze [heap-dump-file]",
	Short: "Analyze a heap dump file",
	Long: `Analyze a heap dump file and display memory usage statistics.

Example:
  heapbuddy analyze heap.hprof
  heapbuddy analyze heap.hprof --max-classes 20
  heapbuddy analyze heap.hprof --json`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		filename := args[0]

		// Validate the input file before doing any work.
		fileInfo, err := os.Stat(filename)
		if err != nil {
			return fmt.Errorf("cannot access %q: %w", filename, err)
		}
		if fileInfo.IsDir() {
			return fmt.Errorf("%q is a directory, expected a .hprof file", filename)
		}

		logf("Analyzing heap dump: %s (%s)\n", filename, formatBytes(fileInfo.Size()))
		res, err := pipeline.Analyze(filename, pipeline.Options{Debug: debug, TempDir: analyzeTempDir})
		if err != nil {
			return err
		}
		defer res.Close()
		stats, fullReport, analyzer := res.Stats, res.Report, res.Analyzer
		logf("Analysis complete.\n")
		for _, w := range stats.Warnings {
			logf("WARNING: %s\n", w)
		}

		// JSON output mode: emit only the machine-readable report on stdout.
		if generateJSON {
			jsonData, err := json.MarshalIndent(fullReport, "", "  ")
			if err != nil {
				return fmt.Errorf("marshaling JSON: %w", err)
			}
			fmt.Println(string(jsonData))
			return nil
		}

		// Print heap summary.
		fmt.Printf("\n═══════════════════════════════════════════════════════════════════\n")
		fmt.Printf("  HEAP SUMMARY\n")
		fmt.Printf("═══════════════════════════════════════════════════════════════════\n")
		fmt.Printf("  Total Objects:    %s\n", formatCount(float64(stats.ObjectCount)))
		fmt.Printf("  Total Classes:    %s\n", formatCount(float64(stats.ClassCount)))
		fmt.Printf("  Total Heap Size:  %s\n", formatBytes(stats.TotalBytes))
		if n := fullReport.UnreachableBytes; n > 0 {
			fmt.Printf("  Live:             %s\n", formatBytes(fullReport.LiveBytes()))
			fmt.Printf("  Unreachable:      %s in %s objects (garbage not yet collected)\n",
				formatBytes(n), formatCount(float64(fullReport.UnreachableObjects)))
		}
		fmt.Printf("  Instance Objects: %s (%s)\n", formatCount(float64(stats.ObjectCount-stats.ArrayCount)), formatBytes(stats.InstanceBytes))
		fmt.Printf("  Array Objects:    %s (%s)\n", formatCount(float64(stats.ArrayCount)), formatBytes(stats.ArrayBytes))
		if stats.JavaStringCount > 0 {
			fmt.Printf("  String Objects:   %s (%s)\n", formatCount(float64(stats.JavaStringCount)), formatBytes(stats.JavaStringBytes))
		}
		fmt.Printf("  GC Roots:         %d\n", stats.GCRootCount)
		fmt.Printf("  Threads:          %d\n", len(stats.ThreadRoots))
		if v := stats.SystemProps["java.runtime.version"]; v != "" {
			fmt.Printf("  JVM:              %s\n", v)
		}
		verified := "assumed"
		if stats.Layout.Verified {
			verified = "verified from object addresses"
		}
		fmt.Printf("  Object Layout:    %s (%s)\n", stats.Layout.Name, verified)

		printLeakSuspects(fullReport.LeakSuspects, analyzer)

		// Print ranked top issues with reclaimable-overhead headline.
		if ti := fullReport.TopIssues; ti != nil && len(ti.Issues) > 0 {
			fmt.Printf("\n═══════════════════════════════════════════════════════════════════\n")
			fmt.Printf("  TOP ISSUES — reclaimable overhead: %s (%.1f%% of heap)\n",
				formatBytes(ti.ReclaimableBytes), ti.ReclaimablePercent)
			fmt.Printf("═══════════════════════════════════════════════════════════════════\n")
			for _, is := range ti.Issues {
				note := ""
				if !is.Reclaimable {
					note = "  (structural)"
				}
				fmt.Printf("  [%-6s] %-32s %10s (%4.1f%% of heap)%s\n",
					strings.ToUpper(is.Severity), is.Title, formatBytes(is.Bytes), is.Percent, note)
			}
		}

		// Print class histogram.
		fmt.Printf("\n═══════════════════════════════════════════════════════════════════\n")
		fmt.Printf("  CLASS HISTOGRAM (top %d)\n", maxClasses)
		fmt.Printf("═══════════════════════════════════════════════════════════════════\n")
		fmt.Printf("%-50s %10s %15s %15s\n", "Class Name", "Count", "Shallow Size", "Avg Size")
		fmt.Printf("%s\n", strings.Repeat("─", 91))

		type classEntry struct {
			info  *types.ClassInfo
			total int64
		}
		entries := make([]classEntry, 0, len(stats.Classes))
		for _, info := range stats.Classes {
			total := info.InstanceSize + info.ArrayBytes
			entries = append(entries, classEntry{info, total})
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].total != entries[j].total {
				return entries[i].total > entries[j].total
			}
			return entries[i].info.ClassName < entries[j].info.ClassName
		})

		count := 0
		for _, entry := range entries {
			if count >= maxClasses {
				break
			}
			info := entry.info
			if info.ClassName == "" {
				continue
			}
			var avgSize float64
			if info.InstanceCount > 0 {
				avgSize = float64(entry.total) / float64(info.InstanceCount)
			}
			fmt.Printf("%-50s %10d %15s %15.1f\n",
				info.ClassName,
				info.InstanceCount,
				formatBytes(entry.total),
				avgSize)
			count++
		}

		// Print "Where Memory Goes" from full analysis.
		if fullReport.MemoryByClass != nil && len(fullReport.MemoryByClass.Entries) > 0 {
			fmt.Printf("\n═══════════════════════════════════════════════════════════════════\n")
			fmt.Printf("  WHERE MEMORY GOES (by Class, ≥0.1%% of heap)\n")
			fmt.Printf("═══════════════════════════════════════════════════════════════════\n")
			fmt.Printf("%-50s %10s %15s %8s\n", "Class Name", "Instances", "Shallow Size", "% Heap")
			fmt.Printf("%s\n", strings.Repeat("─", 84))

			maxEntries := 20
			for i, entry := range fullReport.MemoryByClass.Entries {
				if i >= maxEntries {
					fmt.Printf("  ... and %d more classes\n", len(fullReport.MemoryByClass.Entries)-maxEntries)
					break
				}
				fmt.Printf("%-50s %10d %15s %7.1f%%\n",
					entry.ClassName,
					entry.InstanceCount,
					formatBytes(entry.ShallowBytes),
					entry.Percent)
			}
		}

		// Print duplicate strings.
		if fullReport.DuplicateStrings != nil && fullReport.DuplicateStrings.TotalStrings > 0 {
			ds := fullReport.DuplicateStrings
			fmt.Printf("\n═══════════════════════════════════════════════════════════════════\n")
			fmt.Printf("  DUPLICATE STRINGS\n")
			fmt.Printf("═══════════════════════════════════════════════════════════════════\n")
			fmt.Printf("  Total String Objects:  %d\n", ds.TotalStrings)
			fmt.Printf("  Unique Strings:        %d\n", ds.UniqueStrings)
			fmt.Printf("  Duplicate Groups:      %d\n", ds.DuplicateGroups)
			fmt.Printf("  Wasted Memory:         %s (%.1f%% of heap)\n", formatBytes(ds.TotalWastedBytes), ds.WastedPercent)

			if len(ds.Groups) > 0 {
				fmt.Printf("\n  Top Duplicated Strings:\n")
				fmt.Printf("  %-60s %8s %12s\n", "Value", "Count", "Wasted")
				fmt.Printf("  %s\n", strings.Repeat("─", 82))
				for i, group := range ds.Groups {
					if i >= maxDuplicates {
						break
					}
					displayValue := group.Value
					if len(displayValue) > 58 {
						displayValue = displayValue[:55] + "..."
					}
					fmt.Printf("  %-60s %8d %12s\n",
						fmt.Sprintf("\"%s\"", displayValue),
						group.Count,
						formatBytes(group.WastedBytes))
				}
			}
		}

		// Print collection waste.
		if fullReport.CollectionWaste != nil && fullReport.CollectionWaste.TotalCollections > 0 {
			cw := fullReport.CollectionWaste
			fmt.Printf("\n═══════════════════════════════════════════════════════════════════\n")
			fmt.Printf("  COLLECTION UTILIZATION\n")
			fmt.Printf("═══════════════════════════════════════════════════════════════════\n")
			fmt.Printf("  Total Collections:     %d\n", cw.TotalCollections)
			fmt.Printf("  Empty Collections:     %d\n", cw.EmptyCollections)
			fmt.Printf("  Oversized Collections: %d\n", cw.OversizedCollections)
			fmt.Printf("  Wasted Memory:         %s (%.1f%% of heap)\n", formatBytes(cw.TotalWastedBytes), cw.WastedPercent)
		}

		// Print boxed numbers.
		if fullReport.BoxedNumbers != nil && fullReport.BoxedNumbers.TotalCount > 0 {
			bn := fullReport.BoxedNumbers
			fmt.Printf("\n═══════════════════════════════════════════════════════════════════\n")
			fmt.Printf("  BOXED PRIMITIVES\n")
			fmt.Printf("═══════════════════════════════════════════════════════════════════\n")
			fmt.Printf("  Total Boxed Objects:   %d\n", bn.TotalCount)
			fmt.Printf("  Total Memory:          %s\n", formatBytes(bn.TotalBytes))
			fmt.Printf("  Estimated Waste:       %s (%.1f%% of heap)\n", formatBytes(bn.WastedBytes), bn.WastedPercent)
			if len(bn.ByType) > 0 {
				fmt.Printf("\n  %-30s %10s %15s\n", "Type", "Count", "Bytes")
				fmt.Printf("  %s\n", strings.Repeat("─", 57))
				for _, bt := range bn.ByType {
					fmt.Printf("  %-30s %10d %15s\n", bt.ClassName, bt.Count, formatBytes(bt.Bytes))
				}
			}
		}

		// Print per-object header overhead.
		if fullReport.ObjectHeaders != nil && fullReport.ObjectHeaders.OverheadBytes > 0 {
			oh := fullReport.ObjectHeaders
			fmt.Printf("\n═══════════════════════════════════════════════════════════════════\n")
			fmt.Printf("  OBJECT HEADER OVERHEAD\n")
			fmt.Printf("═══════════════════════════════════════════════════════════════════\n")
			fmt.Printf("  Objects:               %s\n", formatCount(float64(oh.TotalObjects)))
			fmt.Printf("  Header Size:           %d B / object, %d B / array\n", oh.ObjectHeader, oh.ArrayHeader)
			fmt.Printf("  Total Overhead:        %s (%.1f%% of heap)\n", formatBytes(oh.OverheadBytes), oh.Percent)
			if len(oh.Entries) > 0 {
				fmt.Printf("\n  %-50s %10s %15s %8s\n", "Class Name", "Objects", "Overhead", "% Heap")
				fmt.Printf("  %s\n", strings.Repeat("─", 86))
				for _, e := range oh.Entries {
					fmt.Printf("  %-50s %10d %15s %7.1f%%\n", e.ClassName, e.ObjectCount, formatBytes(e.OverheadBytes), e.Percent)
				}
			}
		}

		// Print primitive-array waste.
		if aw := fullReport.ArrayWaste; aw != nil && (aw.SparseBytes > 0 || aw.HumongousBytes > 0) {
			fmt.Printf("\n═══════════════════════════════════════════════════════════════════\n")
			fmt.Printf("  ARRAY WASTE\n")
			fmt.Printf("═══════════════════════════════════════════════════════════════════\n")
			fmt.Printf("  Empty/Sparse Arrays:   %s in %s arrays (%.1f%% of heap)\n",
				formatBytes(aw.SparseBytes), formatCount(float64(aw.SparseCount)), aw.SparsePercent)
			fmt.Printf("  Humongous Arrays:      %s in %s arrays (≥%s each)\n",
				formatBytes(aw.HumongousBytes), formatCount(float64(aw.HumongousCount)), formatBytes(1<<20))
			fmt.Printf("  Largest Single Array:  %s\n", formatBytes(aw.LargestArrayBytes))
		}

		// Print recommendations.
		if len(fullReport.Recommendations) > 0 {
			fmt.Printf("\n═══════════════════════════════════════════════════════════════════\n")
			fmt.Printf("  RECOMMENDATIONS\n")
			fmt.Printf("═══════════════════════════════════════════════════════════════════\n")
			for i, rec := range fullReport.Recommendations {
				severity := strings.ToUpper(rec.Severity)
				fmt.Printf("\n  %d. [%s] %s\n", i+1, severity, rec.Title)
				fmt.Printf("     %s\n", rec.Description)
				fmt.Printf("     Estimated savings: %s (%.1f%% of heap)\n", formatBytes(rec.EstimatedSaved), rec.SavedPercent)
			}
		}

		if analyzeCollections {
			printCollectionWaste(fullReport.CollectionWaste)
		}
		if analyzeThreads {
			printThreads(fullReport.Threads)
		}
		leaked := 0
		for _, l := range fullReport.ClassLoaders {
			if l.Leak != "" {
				leaked++
			}
		}
		if leaked > 0 && !analyzeClassLoaders {
			fmt.Printf("\n  %d class loaders look leaked; see --analyze-classloaders.\n", leaked)
		}
		if analyzeClassLoaders {
			printClassLoaders(fullReport.ClassLoaders)
		}

		return nil
	},
}

func init() {
	rootCmd.AddCommand(analyzeCmd)

	analyzeCmd.Flags().BoolVar(&analyzeCollections, "analyze-collections", false, "List the collections that waste the most memory")
	analyzeCmd.Flags().BoolVar(&analyzeThreads, "analyze-threads", false, "List threads by retained size, with their stacks and local variables")
	analyzeCmd.Flags().BoolVar(&analyzeClassLoaders, "analyze-classloaders", false, "List class loaders by retained size")
	analyzeCmd.Flags().IntVar(&maxChainLength, "max-chain", 25, "Maximum length of the reference chains shown for leak suspects")
	analyzeCmd.Flags().BoolVar(&debug, "debug", false, "Enable debug logging")
	analyzeCmd.Flags().BoolVar(&generateJSON, "json", false, "Output analysis results as JSON")
	analyzeCmd.Flags().IntVar(&maxClasses, "max-classes", 10, "Maximum number of classes to display")
	analyzeCmd.Flags().IntVar(&maxDuplicates, "max-duplicates", 10, "Maximum number of duplicates to display")

	analyzeCmd.Flags().StringVar(&analyzeTempDir, "temp-dir", envStr("HEAPBUDDY_TEMP_DIR", ""), "Directory for the working files of large dumps (default: OS temp dir)")

	// Accepted so existing scripts keep working: these results are now always
	// part of the report, or (the load factor) never had an effect.
	for _, name := range []string{"analyze-strings", "show-strings-detail", "show-threads", "find-leaks"} {
		analyzeCmd.Flags().Bool(name, false, "")
		_ = analyzeCmd.Flags().MarkDeprecated(name, "it no longer has any effect")
	}
	analyzeCmd.Flags().Float64("min-load-factor", 0, "")
	_ = analyzeCmd.Flags().MarkDeprecated("min-load-factor", "it no longer has any effect")
}

func printLeakSuspects(suspects []types.LeakSuspect, analyzer *analysis.MemoryAnalyzer) {
	fmt.Printf("\n═══════════════════════════════════════════════════════════════════\n")
	fmt.Printf("  LEAK SUSPECTS\n")
	fmt.Printf("═══════════════════════════════════════════════════════════════════\n")
	if len(suspects) == 0 {
		fmt.Printf("  None: no object or class exclusively retains a large share of the heap.\n")
		return
	}
	for i, s := range suspects {
		who := s.ClassName
		switch {
		case s.IsLoader:
			who = "leaked class loader " + who
		case s.IsClass:
			who = "static fields of " + who
		case s.Count > 1:
			who = fmt.Sprintf("%d x %s", s.Count, who)
		}
		fmt.Printf("  %d. %s retains %s (%.1f%% of live heap)\n", i+1, who, formatBytes(s.RetainedBytes), s.Percent)
		if s.IsLoader {
			printChain(s.Path)
			continue
		}
		if s.AccumulationID != s.ObjectID {
			fmt.Printf("     accumulates in %s @0x%x (%s, %d direct children)\n",
				s.AccumulationClass, s.AccumulationID, formatBytes(s.AccumulationRetained), s.AccumulationChildren)
		}
		printChain(analyzer.Graph().RetentionChain(s.AccumulationID, maxChainLength, 50000))
	}
}

// printChain prints a reference chain, GC root first.
func printChain(steps []types.ChainStep) {
	for _, step := range steps {
		note := ""
		if step.RootType != "" {
			note = " (GC root: " + step.RootType + ")"
		}
		field := step.Field
		switch {
		case strings.HasPrefix(field, "<"):
			field = " " + field
		case field != "" && !strings.HasPrefix(field, "["):
			field = "." + field
		}
		kind := ""
		if step.IsClass {
			kind = "class "
		}
		fmt.Printf("       %s%s%s%s\n", kind, step.ClassName, field, note)
	}
}

func printHeading(title string) {
	line := strings.Repeat("═", 67)
	fmt.Printf("\n%s\n  %s\n%s\n", line, title, line)
}

func printThreads(threads []types.ThreadInfo) {
	const maxLocals = 5
	printHeading("THREADS (by retained size)")
	locals := func(vars []types.LocalVariable) {
		for i, v := range vars {
			if i == maxLocals {
				fmt.Printf("            ... and %d more locals\n", len(vars)-i)
				break
			}
			fmt.Printf("          - %s @0x%x (%s)\n", v.ClassName, v.ObjectId, formatBytes(v.RetainedSize))
		}
	}
	for _, t := range threads {
		fmt.Printf("  %q retains %s  %s @0x%x\n", t.ThreadName, formatBytes(t.RetainedSize), t.ClassName, t.ThreadId)
		for _, f := range t.Frames {
			where := f.Source
			switch {
			case f.Line == -3:
				where = "Native Method"
			case where == "":
				where = "Unknown Source"
			case f.Line > 0:
				where = fmt.Sprintf("%s:%d", where, f.Line)
			}
			fmt.Printf("      at %s.%s(%s)\n", f.ClassName, f.Method, where)
			locals(f.Locals)
		}
		locals(t.Locals)
	}
}

func printClassLoaders(loaders []types.ClassLoaderInfo) {
	const maxRows = 30
	printHeading("CLASS LOADERS (by retained size)")
	fmt.Printf("  %-52s %8s %11s %11s\n", "Class loader", "Classes", "Instances", "Retained")
	fmt.Printf("  %s\n", strings.Repeat("─", 85))
	for i, l := range loaders {
		if i >= maxRows && l.Leak == "" {
			continue // leaked ones are always listed
		}
		name := l.ClassName
		if l.Name != "" {
			name += " \"" + l.Name + "\""
		}
		retained := formatBytes(l.RetainedSize)
		if l.ObjectId == 0 {
			retained = "-" // never unloaded
		}
		fmt.Printf("  %-52s %8d %11d %11s\n", name, l.ClassCount, l.InstanceCount, retained)
		switch l.Leak {
		case "stopped":
			fmt.Printf("     LEAK: its web application is %s, but it is still referenced:\n", l.State)
			printChain(l.Path)
		case "duplicate":
			fmt.Printf("     POSSIBLE LEAK: %d of its classes were loaded again by another such loader. It is referenced by:\n", l.DuplicateClasses)
			printChain(l.Path)
		}
	}
	if len(loaders) > maxRows {
		fmt.Printf("  %d class loaders in total\n", len(loaders))
	}
}

func printCollectionWaste(r *types.CollectionWasteReport) {
	const maxRows = 20
	fmt.Printf("\n  %-45s %-10s %9s %9s %12s\n", "Collection", "Problem", "Elements", "Capacity", "Wasted")
	fmt.Printf("  %s\n", strings.Repeat("─", 89))
	for i, c := range r.Collections {
		if i >= maxRows {
			fmt.Printf("  ... and %d more\n", len(r.Collections)-maxRows)
			break
		}
		fmt.Printf("  %-45s %-10s %9d %9d %12s\n", c.ClassName, c.WasteType, c.Used, c.Capacity, formatBytes(c.WastedBytes))
	}
}
