package domain

import (
	"sort"
	"strings"
	"time"
)

// ScheduleOrder предпочитает длинные мутационные задачи внутри одной
// группы очереди. Не меняет порядок пакетов и не резервирует ресурсы по ETA.
func ScheduleOrder(s *State) []*Entry {
	var queue []*Entry
	for _, e := range s.Entries {
		if e.Status == "queued" {
			queue = append(queue, e)
		}
	}
	sortEntries(queue)
	var costs map[string]float64
	for first := 0; first < len(queue); {
		start := queue[first]
		if !strings.HasPrefix(start.Job.Profile, "mutation-") || start.Job.Batch == "" {
			first++
			continue
		}
		end := first + 1
		for end < len(queue) {
			next := queue[end]
			if next.Job.Batch != start.Job.Batch || next.Job.Priority != start.Job.Priority ||
				!next.Submitted.Truncate(time.Second).Equal(start.Submitted.Truncate(time.Second)) ||
				!strings.HasPrefix(next.Job.Profile, "mutation-") {
				break
			}
			end++
		}
		if end-first > 1 {
			if costs == nil {
				costs = map[string]float64{}
				for key, values := range HistoricalDurations(s) {
					if len(values) >= 3 {
						sort.Float64s(values)
						costs[key] = values[(len(values)-1)*3/4]
					}
				}
			}
			var known []*Entry
			var positions []int
			for i := first; i < end; i++ {
				if costs[EntryKey(s.Config, queue[i])] > 0 {
					known = append(known, queue[i])
					positions = append(positions, i)
				}
			}
			sort.SliceStable(known, func(i, j int) bool {
				return costs[EntryKey(s.Config, known[i])] > costs[EntryKey(s.Config, known[j])]
			})
			for i, entry := range known {
				queue[positions[i]] = entry
			}
		}
		first = end
	}
	return queue
}
