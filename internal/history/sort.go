package history

import "sort"

// SortNewest orders records newest first by Ended (stable).
func SortNewest(r []Record) { sortNewest(r) }

func sortNewest(r []Record) {
	sort.SliceStable(r, func(i, j int) bool { return r[i].Ended.After(r[j].Ended) })
}
