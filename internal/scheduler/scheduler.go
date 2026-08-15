package scheduler

import (
	"container/heap"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/monorepo-build/monorepo-build/internal/config"
	"github.com/monorepo-build/monorepo-build/internal/graph"
)

const (
	DefaultBuildTime     = 10
	DefaultFanOutThreshold = 5
)

type PackageBuildInfo struct {
	Name         string
	BuildTime    int
	Dependencies []string
	Dependents   []string
}

type CriticalPathResult struct {
	ComponentID   int
	Path          []string
	TotalTime     int
	PackageTimes  map[string]int
}

type ScheduledPackage struct {
	Name      string
	StartTime int
	EndTime   int
	Worker    int
	BuildTime int
}

type ScheduleResult struct {
	Scheduled       []*ScheduledPackage
	Makespan        int
	CriticalPathLen int
	Efficiency      float64
	Workers         int
	CriticalPaths   []*CriticalPathResult
}

type BottleneckType string

const (
	BottleneckSerial     BottleneckType = "serial"
	BottleneckFanOut     BottleneckType = "fan_out"
	BottleneckResource   BottleneckType = "resource_idle"
)

type Bottleneck struct {
	Type         BottleneckType
	Package      string
	Description  string
	Impact       string
	Suggestion   string
	AffectedPkgs []string
}

type WhatIfResult struct {
	OriginalMakespan   int
	OptimizedMakespan  int
	Reduction          int
	ReductionPercent   float64
	OriginalCritical   int
	OptimizedCritical  int
	Speedups           map[string]int
}

type BuildTimesSource string

const (
	BuildTimesSourceConfig  BuildTimesSource = "config"
	BuildTimesSourceHistory BuildTimesSource = "history"
)

type Scheduler struct {
	graph            *graph.Graph
	config           *config.Config
	buildTimes       map[string]int
	buildTimesSource BuildTimesSource
	pkgInfo          map[string]*PackageBuildInfo
}

func New(g *graph.Graph, cfg *config.Config) *Scheduler {
	s := &Scheduler{
		graph:            g,
		config:           cfg,
		buildTimes:       make(map[string]int),
		buildTimesSource: BuildTimesSourceConfig,
		pkgInfo:          make(map[string]*PackageBuildInfo),
	}
	s.loadBuildTimes()
	s.buildPackageInfo()
	return s
}

func NewWithHistory(g *graph.Graph, cfg *config.Config, historyTimes map[string]int) *Scheduler {
	s := &Scheduler{
		graph:            g,
		config:           cfg,
		buildTimes:       make(map[string]int),
		buildTimesSource: BuildTimesSourceHistory,
		pkgInfo:          make(map[string]*PackageBuildInfo),
	}
	s.loadBuildTimesWithHistory(historyTimes)
	s.buildPackageInfo()
	return s
}

func (s *Scheduler) loadBuildTimes() {
	for name := range s.graph.Packages {
		s.buildTimes[name] = s.config.GetBuildTime(name)
	}
}

func (s *Scheduler) loadBuildTimesWithHistory(historyTimes map[string]int) {
	for name := range s.graph.Packages {
		if t, ok := historyTimes[name]; ok {
			s.buildTimes[name] = t
		} else {
			s.buildTimes[name] = s.config.GetBuildTime(name)
		}
	}
}

func (s *Scheduler) GetBuildTimesSource() BuildTimesSource {
	return s.buildTimesSource
}

func (s *Scheduler) buildPackageInfo() {
	for name, pkg := range s.graph.Packages {
		deps := make([]string, 0)
		if depList, ok := s.graph.AdjList[name]; ok {
			deps = append(deps, depList...)
		}

		dependents := make([]string, 0)
		if depList, ok := s.graph.RevAdj[name]; ok {
			dependents = append(dependents, depList...)
		}

		s.pkgInfo[name] = &PackageBuildInfo{
			Name:         name,
			BuildTime:    s.buildTimes[name],
			Dependencies: deps,
			Dependents:   dependents,
		}
		_ = pkg
	}
}

func (s *Scheduler) OverrideBuildTime(pkgName string, time int) {
	if _, ok := s.pkgInfo[pkgName]; ok {
		s.pkgInfo[pkgName].BuildTime = time
		s.buildTimes[pkgName] = time
	}
}

func (s *Scheduler) GetBuildTime(pkgName string) int {
	if t, ok := s.buildTimes[pkgName]; ok {
		return t
	}
	return DefaultBuildTime
}

func (s *Scheduler) CriticalPathAnalysis() []*CriticalPathResult {
	components := s.findConnectedComponents()
	var results []*CriticalPathResult

	for compID, component := range components {
		result := s.computeCriticalPath(component, compID)
		if result != nil {
			results = append(results, result)
		}
	}

	sort.Slice(results, func(i, j int) bool {
		return results[i].TotalTime > results[j].TotalTime
	})

	return results
}

func (s *Scheduler) findConnectedComponents() [][]string {
	visited := make(map[string]bool)
	var components [][]string

	for name := range s.pkgInfo {
		if !visited[name] {
			component := s.bfsComponent(name, visited)
			components = append(components, component)
		}
	}

	return components
}

func (s *Scheduler) bfsComponent(start string, visited map[string]bool) []string {
	var component []string
	queue := []string{start}
	visited[start] = true

	for len(queue) > 0 {
		node := queue[0]
		queue = queue[1:]
		component = append(component, node)

		info := s.pkgInfo[node]
		for _, dep := range info.Dependencies {
			if !visited[dep] {
				visited[dep] = true
				queue = append(queue, dep)
			}
		}
		for _, dep := range info.Dependents {
			if !visited[dep] {
				visited[dep] = true
				queue = append(queue, dep)
			}
		}
	}

	return component
}

func (s *Scheduler) computeCriticalPath(component []string, compID int) *CriticalPathResult {
	if len(component) == 0 {
		return nil
	}

	compSet := make(map[string]bool)
	for _, name := range component {
		compSet[name] = true
	}

	inDegree := make(map[string]int)
	for _, name := range component {
		inDegree[name] = 0
	}
	for _, name := range component {
		info := s.pkgInfo[name]
		for _, dep := range info.Dependencies {
			if compSet[dep] {
				inDegree[name]++
			}
		}
	}

	var queue []string
	for name, deg := range inDegree {
		if deg == 0 {
			queue = append(queue, name)
		}
	}

	dist := make(map[string]int)
	prev := make(map[string]string)
	for _, name := range component {
		dist[name] = s.pkgInfo[name].BuildTime
		prev[name] = ""
	}

	var topoOrder []string
	for len(queue) > 0 {
		node := queue[0]
		queue = queue[1:]
		topoOrder = append(topoOrder, node)

		info := s.pkgInfo[node]
		for _, dependent := range info.Dependents {
			if !compSet[dependent] {
				continue
			}
			inDegree[dependent]--
			if inDegree[dependent] == 0 {
				queue = append(queue, dependent)
			}
			if dist[node]+s.pkgInfo[dependent].BuildTime > dist[dependent] {
				dist[dependent] = dist[node] + s.pkgInfo[dependent].BuildTime
				prev[dependent] = node
			}
		}
	}

	maxDist := 0
	endNode := ""
	for _, name := range component {
		if dist[name] > maxDist {
			maxDist = dist[name]
			endNode = name
		}
	}

	var path []string
	cur := endNode
	for cur != "" {
		path = append([]string{cur}, path...)
		cur = prev[cur]
	}

	if len(path) == 0 {
		path = []string{component[0]}
		maxDist = s.pkgInfo[component[0]].BuildTime
	}

	pkgTimes := make(map[string]int)
	for _, name := range path {
		pkgTimes[name] = s.pkgInfo[name].BuildTime
	}

	return &CriticalPathResult{
		ComponentID:  compID,
		Path:         path,
		TotalTime:    maxDist,
		PackageTimes: pkgTimes,
	}
}

type priorityItem struct {
	name        string
	criticalLen int
	index       int
}

type priorityQueue []*priorityItem

func (pq priorityQueue) Len() int { return len(pq) }

func (pq priorityQueue) Less(i, j int) bool {
	return pq[i].criticalLen > pq[j].criticalLen
}

func (pq priorityQueue) Swap(i, j int) {
	pq[i], pq[j] = pq[j], pq[i]
	pq[i].index = i
	pq[j].index = j
}

func (pq *priorityQueue) Push(x interface{}) {
	n := len(*pq)
	item := x.(*priorityItem)
	item.index = n
	*pq = append(*pq, item)
}

func (pq *priorityQueue) Pop() interface{} {
	old := *pq
	n := len(old)
	item := old[n-1]
	old[n-1] = nil
	item.index = -1
	*pq = old[0 : n-1]
	return item
}

func (s *Scheduler) computeRemainingCriticalPaths() map[string]int {
	remaining := make(map[string]int)
	for name := range s.pkgInfo {
		remaining[name] = s.computeLongestPathFrom(name)
	}
	return remaining
}

func (s *Scheduler) computeLongestPathFrom(start string) int {
	visited := make(map[string]bool)
	mem := make(map[string]int)

	var dfs func(string) int
	dfs = func(node string) int {
		if v, ok := mem[node]; ok {
			return v
		}
		if visited[node] {
			return 0
		}
		visited[node] = true

		maxDownstream := 0
		info := s.pkgInfo[node]
		for _, dep := range info.Dependents {
			if d := dfs(dep); d > maxDownstream {
				maxDownstream = d
			}
		}

		result := s.pkgInfo[node].BuildTime + maxDownstream
		mem[node] = result
		return result
	}

	return dfs(start)
}

func (s *Scheduler) Schedule(numWorkers int) *ScheduleResult {
	if numWorkers <= 0 {
		numWorkers = 4
	}

	remainingCritical := s.computeRemainingCriticalPaths()

	inDegree := make(map[string]int)
	for name := range s.pkgInfo {
		info := s.pkgInfo[name]
		inDegree[name] = len(info.Dependencies)
	}

	ready := &priorityQueue{}
	heap.Init(ready)

	for name, deg := range inDegree {
		if deg == 0 {
			heap.Push(ready, &priorityItem{
				name:        name,
				criticalLen: remainingCritical[name],
			})
		}
	}

	type workerState struct {
		availableAt int
		currentPkg  string
	}
	workers := make([]*workerState, numWorkers)
	for i := 0; i < numWorkers; i++ {
		workers[i] = &workerState{availableAt: 0}
	}

	scheduled := make(map[string]*ScheduledPackage)
	completed := make(map[string]bool)
	currentTime := 0

	for len(scheduled) < len(s.pkgInfo) {
		for _, w := range workers {
			if w.availableAt == currentTime && w.currentPkg != "" {
				finishedPkg := w.currentPkg
				w.currentPkg = ""
				completed[finishedPkg] = true

				info := s.pkgInfo[finishedPkg]
				for _, dependent := range info.Dependents {
					inDegree[dependent]--
					if inDegree[dependent] == 0 {
						heap.Push(ready, &priorityItem{
							name:        dependent,
							criticalLen: remainingCritical[dependent],
						})
					}
				}
			}
		}

		for ready.Len() > 0 {
			assigned := false
			for i, w := range workers {
				if w.availableAt <= currentTime && w.currentPkg == "" {
					item := heap.Pop(ready).(*priorityItem)
					pkgName := item.name
					bt := s.pkgInfo[pkgName].BuildTime

					sp := &ScheduledPackage{
						Name:      pkgName,
						StartTime: currentTime,
						EndTime:   currentTime + bt,
						Worker:    i,
						BuildTime: bt,
					}
					scheduled[pkgName] = sp

					workers[i].availableAt = sp.EndTime
					workers[i].currentPkg = pkgName

					assigned = true
					break
				}
			}
			if !assigned {
				break
			}
		}

		nextTime := -1
		for _, w := range workers {
			if w.availableAt > currentTime && (nextTime == -1 || w.availableAt < nextTime) {
				nextTime = w.availableAt
			}
		}
		if nextTime == -1 {
			if len(scheduled) < len(s.pkgInfo) {
				currentTime++
				continue
			}
			break
		}
		currentTime = nextTime
	}

	makespan := 0
	for _, sp := range scheduled {
		if sp.EndTime > makespan {
			makespan = sp.EndTime
		}
	}

	criticalPaths := s.CriticalPathAnalysis()
	criticalLen := 0
	if len(criticalPaths) > 0 {
		criticalLen = criticalPaths[0].TotalTime
	}

	efficiency := 0.0
	if makespan > 0 {
		efficiency = float64(criticalLen) / float64(makespan)
	}

	var scheduledList []*ScheduledPackage
	for _, sp := range scheduled {
		scheduledList = append(scheduledList, sp)
	}
	sort.Slice(scheduledList, func(i, j int) bool {
		if scheduledList[i].StartTime != scheduledList[j].StartTime {
			return scheduledList[i].StartTime < scheduledList[j].StartTime
		}
		return scheduledList[i].Name < scheduledList[j].Name
	})

	return &ScheduleResult{
		Scheduled:       scheduledList,
		Makespan:        makespan,
		CriticalPathLen: criticalLen,
		Efficiency:      efficiency,
		Workers:         numWorkers,
		CriticalPaths:   criticalPaths,
	}
}

func (s *Scheduler) DetectBottlenecks(schedule *ScheduleResult, fanOutThreshold int) []*Bottleneck {
	if fanOutThreshold <= 0 {
		fanOutThreshold = DefaultFanOutThreshold
	}

	var bottlenecks []*Bottleneck

	criticalPaths := s.CriticalPathAnalysis()
	criticalSet := make(map[string]bool)
	for _, cp := range criticalPaths {
		for _, name := range cp.Path {
			criticalSet[name] = true
		}
	}

	for name, info := range s.pkgInfo {
		if !criticalSet[name] {
			continue
		}

		hasParallelBefore := false
		hasParallelAfter := false

		for _, dep := range info.Dependencies {
			depInfo := s.pkgInfo[dep]
			if len(depInfo.Dependents) > 1 {
				hasParallelBefore = true
				break
			}
		}

		for _, dep := range info.Dependents {
			depInfo := s.pkgInfo[dep]
			if len(depInfo.Dependencies) > 1 {
				hasParallelAfter = true
				break
			}
		}

		if info.BuildTime >= 10 && (len(info.Dependencies) > 0 || hasParallelBefore) && (len(info.Dependents) > 0 || hasParallelAfter) {
			var affected []string
			affected = append(affected, info.Dependents...)

			bottlenecks = append(bottlenecks, &Bottleneck{
				Type:        BottleneckSerial,
				Package:     name,
				Description: fmt.Sprintf("Package '%s' is on the critical path and takes %ds to build, with parallel opportunities before and after.", name, info.BuildTime),
				Impact:      fmt.Sprintf("Serializes %d downstream package(s)", len(info.Dependents)),
				Suggestion:  "Consider splitting this package into smaller, independently buildable modules.",
				AffectedPkgs: affected,
			})
		}
	}

	for name, info := range s.pkgInfo {
		outDegree := len(info.Dependents)
		if outDegree >= fanOutThreshold {
			bottlenecks = append(bottlenecks, &Bottleneck{
				Type:        BottleneckFanOut,
				Package:     name,
				Description: fmt.Sprintf("Package '%s' has %d direct dependents (out-degree: %d).", name, outDegree, outDegree),
				Impact:      fmt.Sprintf("%d packages are blocked until this completes", outDegree),
				Suggestion:  "Consider refactoring to reduce coupling, or optimize this package's build time.",
				AffectedPkgs: info.Dependents,
			})
		}
	}

	if schedule != nil {
		idlePeriods := s.detectIdlePeriods(schedule)
		for _, period := range idlePeriods {
			duration := period.end - period.start
			if duration >= 2 {
				bottlenecks = append(bottlenecks, &Bottleneck{
					Type:        BottleneckResource,
					Package:     "",
					Description: fmt.Sprintf("Worker idle period from %ds to %ds (duration: %ds).", period.start, period.end, duration),
					Impact:      fmt.Sprintf("%d worker(s) were idle during this time", period.numIdle),
					Suggestion:  "Review dependency structure to improve parallelism opportunities.",
					AffectedPkgs: nil,
				})
			}
		}
	}

	return bottlenecks
}

type idlePeriod struct {
	start    int
	end      int
	numIdle  int
}

func (s *Scheduler) detectIdlePeriods(schedule *ScheduleResult) []idlePeriod {
	if schedule == nil || schedule.Workers <= 0 {
		return nil
	}

	events := make(map[int][]int)
	for _, sp := range schedule.Scheduled {
		events[sp.StartTime] = append(events[sp.StartTime], sp.Worker)
		events[sp.EndTime] = append(events[sp.EndTime], -sp.Worker-1)
	}

	var times []int
	for t := range events {
		times = append(times, t)
	}
	sort.Ints(times)

	activeWorkers := make(map[int]bool)
	var periods []idlePeriod
	prevTime := 0

	for _, t := range times {
		if t > prevTime {
			numIdle := schedule.Workers - len(activeWorkers)
			if numIdle > 0 {
				periods = append(periods, idlePeriod{
					start:   prevTime,
					end:     t,
					numIdle: numIdle,
				})
			}
		}

		for _, e := range events[t] {
			if e >= 0 {
				activeWorkers[e] = true
			} else {
				workerIdx := -e - 1
				delete(activeWorkers, workerIdx)
			}
		}
		prevTime = t
	}

	return periods
}

func (s *Scheduler) WhatIfAnalysis(numWorkers int, speedups map[string]int) (*WhatIfResult, error) {
	originalTimes := make(map[string]int)
	for name, t := range s.buildTimes {
		originalTimes[name] = t
	}

	originalSchedule := s.Schedule(numWorkers)
	originalMakespan := originalSchedule.Makespan
	originalCritical := originalSchedule.CriticalPathLen

	for pkgName, newTime := range speedups {
		if _, ok := s.pkgInfo[pkgName]; !ok {
			return nil, fmt.Errorf("package not found: %s", pkgName)
		}
		if newTime < 0 {
			return nil, fmt.Errorf("invalid build time for %s: %d", pkgName, newTime)
		}
		s.OverrideBuildTime(pkgName, newTime)
	}

	optimizedSchedule := s.Schedule(numWorkers)
	optimizedMakespan := optimizedSchedule.Makespan
	optimizedCritical := optimizedSchedule.CriticalPathLen

	for name, t := range originalTimes {
		s.OverrideBuildTime(name, t)
	}

	reduction := originalMakespan - optimizedMakespan
	reductionPercent := 0.0
	if originalMakespan > 0 {
		reductionPercent = float64(reduction) / float64(originalMakespan) * 100
	}

	return &WhatIfResult{
		OriginalMakespan:  originalMakespan,
		OptimizedMakespan: optimizedMakespan,
		Reduction:         reduction,
		ReductionPercent:  reductionPercent,
		OriginalCritical:  originalCritical,
		OptimizedCritical: optimizedCritical,
		Speedups:          speedups,
	}, nil
}

func (s *ScheduleResult) RenderASCII() string {
	if len(s.Scheduled) == 0 {
		return "No packages scheduled."
	}

	makespan := s.Makespan
	numWorkers := s.Workers

	if makespan > 100 {
		return s.renderASCIICompressed()
	}

	pkgNames := make([]string, 0, len(s.Scheduled))
	seen := make(map[string]bool)
	for _, sp := range s.Scheduled {
		if !seen[sp.Name] {
			seen[sp.Name] = true
			pkgNames = append(pkgNames, sp.Name)
		}
	}
	abbrMap := generateUniqueAbbreviations(pkgNames)

	scheduledByWorker := make([][]*ScheduledPackage, numWorkers)
	for _, sp := range s.Scheduled {
		scheduledByWorker[sp.Worker] = append(scheduledByWorker[sp.Worker], sp)
	}

	criticalPaths := s.getCriticalPaths()
	criticalSet := make(map[string]bool)
	for _, cp := range criticalPaths {
		for _, name := range cp.Path {
			criticalSet[name] = true
		}
	}

	var sb strings.Builder
	sb.WriteString("\n  ────────────────────────────────────────────\n")
	sb.WriteString("  Build Schedule Gantt Chart\n")
	sb.WriteString("  ────────────────────────────────────────────\n\n")

	for w := 0; w < numWorkers; w++ {
		row := make([]byte, makespan)
		for i := range row {
			row[i] = '.'
		}

		for _, sp := range scheduledByWorker[w] {
			abbr := abbrMap[sp.Name]
			for t := sp.StartTime; t < sp.EndTime; t++ {
				if t < makespan {
					idx := t - sp.StartTime
					if idx < len(abbr) {
						row[t] = abbr[idx]
					} else {
						row[t] = abbr[0]
					}
				}
			}
		}

		sb.WriteString(fmt.Sprintf("  W%-2d |%s|\n", w+1, string(row)))
	}

	sb.WriteString("       ")
	for t := 0; t <= makespan; t += 5 {
		if t == 0 {
			sb.WriteString("0")
		} else {
			padding := t - len(fmt.Sprintf("%d", t/5*5)) + 1
			sb.WriteString(strings.Repeat(" ", padding-1))
			sb.WriteString(fmt.Sprintf("%d", t))
		}
	}
	sb.WriteString("\n\n")

	var criticalPkgs []string
	for name := range criticalSet {
		criticalPkgs = append(criticalPkgs, name)
	}
	sort.Strings(criticalPkgs)
	if len(criticalPkgs) > 0 {
		sb.WriteString("  * Critical path packages: ")
		sb.WriteString(strings.Join(criticalPkgs, ", "))
		sb.WriteString("\n\n")
	}

	sb.WriteString(s.renderLegendWithAbbr(abbrMap))

	return sb.String()
}

func (s *ScheduleResult) renderASCIICompressed() string {
	makespan := s.Makespan
	numWorkers := s.Workers
	scale := float64(makespan) / 80.0
	if scale < 1 {
		scale = 1
	}

	compressedLen := int(float64(makespan)/scale) + 1

	pkgNames := make([]string, 0, len(s.Scheduled))
	seen := make(map[string]bool)
	for _, sp := range s.Scheduled {
		if !seen[sp.Name] {
			seen[sp.Name] = true
			pkgNames = append(pkgNames, sp.Name)
		}
	}
	abbrMap := generateUniqueAbbreviations(pkgNames)

	scheduledByWorker := make([][]*ScheduledPackage, numWorkers)
	for _, sp := range s.Scheduled {
		scheduledByWorker[sp.Worker] = append(scheduledByWorker[sp.Worker], sp)
	}

	var sb strings.Builder
	sb.WriteString("\n  ────────────────────────────────────────────\n")
	sb.WriteString(fmt.Sprintf("  Build Schedule Gantt Chart (scaled 1:%.1fs)\n", scale))
	sb.WriteString("  ────────────────────────────────────────────\n\n")

	for w := 0; w < numWorkers; w++ {
		row := make([]byte, compressedLen)
		for i := range row {
			row[i] = '.'
		}

		for _, sp := range scheduledByWorker[w] {
			start := int(float64(sp.StartTime) / scale)
			end := int(float64(sp.EndTime) / scale)
			abbr := abbrMap[sp.Name]
			for t := start; t < end && t < compressedLen; t++ {
				idx := t - start
				if idx < len(abbr) {
					row[t] = abbr[idx]
				} else {
					row[t] = abbr[0]
				}
			}
		}

		sb.WriteString(fmt.Sprintf("  W%-2d |%s|\n", w+1, string(row)))
	}

	sb.WriteString("       ")
	for t := 0; t <= makespan; t += (makespan / 10) {
		if t == 0 {
			sb.WriteString("0")
		} else {
			pos := int(float64(t) / scale)
			label := fmt.Sprintf("%d", t)
			for i := 0; i < pos-len(label)/2; i++ {
				sb.WriteString(" ")
			}
			sb.WriteString(label)
		}
	}
	sb.WriteString("\n\n")

	sb.WriteString(s.renderLegendWithAbbr(abbrMap))
	return sb.String()
}

func (s *ScheduleResult) renderLegend() string {
	var sb strings.Builder

	sb.WriteString("  Legend:\n")
	pkgSet := make(map[string]bool)
	for _, sp := range s.Scheduled {
		pkgSet[sp.Name] = true
	}
	var pkgs []string
	for p := range pkgSet {
		pkgs = append(pkgs, p)
	}
	sort.Strings(pkgs)
	for _, p := range pkgs {
		sb.WriteString(fmt.Sprintf("    %s = %s\n", getAbbreviation(p), p))
	}

	sb.WriteString(fmt.Sprintf("\n  Total makespan: %ds\n", s.Makespan))
	sb.WriteString(fmt.Sprintf("  Critical path length: %ds\n", s.CriticalPathLen))
	sb.WriteString(fmt.Sprintf("  Scheduling efficiency: %.1f%%\n", s.Efficiency*100))
	sb.WriteString(fmt.Sprintf("  Workers: %d\n", s.Workers))

	sb.WriteString("\n  Package Schedule:\n")
	sb.WriteString("  ────────────────────────────────────────────\n")
	sb.WriteString(fmt.Sprintf("  %-20s %8s %8s %8s\n", "Package", "Start", "End", "Worker"))
	sb.WriteString("  ────────────────────────────────────────────\n")

	criticalPaths := s.getCriticalPaths()
	criticalSet := make(map[string]bool)
	for _, cp := range criticalPaths {
		for _, name := range cp.Path {
			criticalSet[name] = true
		}
	}

	sorted := make([]*ScheduledPackage, len(s.Scheduled))
	copy(sorted, s.Scheduled)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].StartTime < sorted[j].StartTime
	})

	for _, sp := range sorted {
		marker := " "
		if criticalSet[sp.Name] {
			marker = "*"
		}
		sb.WriteString(fmt.Sprintf(" %s%-20s %8d %8d %8d\n", marker, sp.Name, sp.StartTime, sp.EndTime, sp.Worker+1))
	}
	sb.WriteString("  ────────────────────────────────────────────\n")

	return sb.String()
}

func (s *ScheduleResult) renderLegendWithAbbr(abbrMap map[string]string) string {
	var sb strings.Builder

	sb.WriteString("  Legend:\n")
	pkgSet := make(map[string]bool)
	for _, sp := range s.Scheduled {
		pkgSet[sp.Name] = true
	}
	var pkgs []string
	for p := range pkgSet {
		pkgs = append(pkgs, p)
	}
	sort.Strings(pkgs)
	for _, p := range pkgs {
		abbr := abbrMap[p]
		if abbr == "" {
			abbr = getAbbreviation(p)
		}
		sb.WriteString(fmt.Sprintf("    %s = %s\n", abbr, p))
	}

	sb.WriteString(fmt.Sprintf("\n  Total makespan: %ds\n", s.Makespan))
	sb.WriteString(fmt.Sprintf("  Critical path length: %ds\n", s.CriticalPathLen))
	sb.WriteString(fmt.Sprintf("  Scheduling efficiency: %.1f%%\n", s.Efficiency*100))
	sb.WriteString(fmt.Sprintf("  Workers: %d\n", s.Workers))

	sb.WriteString("\n  Package Schedule:\n")
	sb.WriteString("  ────────────────────────────────────────────\n")
	sb.WriteString(fmt.Sprintf("  %-4s %-20s %8s %8s %8s\n", "Abbr", "Package", "Start", "End", "Worker"))
	sb.WriteString("  ────────────────────────────────────────────\n")

	criticalPaths := s.getCriticalPaths()
	criticalSet := make(map[string]bool)
	for _, cp := range criticalPaths {
		for _, name := range cp.Path {
			criticalSet[name] = true
		}
	}

	sorted := make([]*ScheduledPackage, len(s.Scheduled))
	copy(sorted, s.Scheduled)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].StartTime < sorted[j].StartTime
	})

	for _, sp := range sorted {
		marker := " "
		if criticalSet[sp.Name] {
			marker = "*"
		}
		abbr := abbrMap[sp.Name]
		if abbr == "" {
			abbr = getAbbreviation(sp.Name)
		}
		sb.WriteString(fmt.Sprintf(" %s%-4s %-20s %8d %8d %8d\n", marker, abbr, sp.Name, sp.StartTime, sp.EndTime, sp.Worker+1))
	}
	sb.WriteString("  ────────────────────────────────────────────\n")

	return sb.String()
}

func generateAbbreviationCandidates(name string) []string {
	var candidates []string

	segments := strings.FieldsFunc(name, func(r rune) bool {
		return r == '/' || r == '-' || r == '_' || r == '.' || r == ':'
	})

	var filteredSegments []string
	for _, seg := range segments {
		if seg != "" && seg != "@" {
			filteredSegments = append(filteredSegments, seg)
		}
	}

	if len(filteredSegments) == 0 {
		return []string{"???"}
	}

	for i := len(filteredSegments) - 1; i >= 0; i-- {
		seg := strings.ToLower(filteredSegments[i])
		if len(seg) >= 3 {
			candidates = append(candidates, seg[:3])
		} else if len(seg) > 0 {
			padded := seg
			for len(padded) < 3 {
				padded += "x"
			}
			candidates = append(candidates, padded)
		}
	}

	if len(filteredSegments) >= 2 {
		for i := len(filteredSegments) - 1; i > 0; i-- {
			seg1 := strings.ToLower(filteredSegments[i-1])
			seg2 := strings.ToLower(filteredSegments[i])
			if len(seg1) >= 1 && len(seg2) >= 2 {
				combined := string(seg1[0]) + seg2[:2]
				candidates = append(candidates, combined)
			}
			if len(seg1) >= 2 && len(seg2) >= 1 {
				combined := seg1[:2] + string(seg2[0])
				candidates = append(candidates, combined)
			}
		}
	}

	var cleanedAll strings.Builder
	for _, seg := range filteredSegments {
		cleanedAll.WriteString(strings.ToLower(seg))
	}
	cleanedStr := cleanedAll.String()
	if len(cleanedStr) >= 3 {
		candidates = append(candidates, cleanedStr[:3])
	}

	seen := make(map[string]bool)
	var uniqueCandidates []string
	for _, c := range candidates {
		if len(c) == 3 && !seen[c] {
			seen[c] = true
			uniqueCandidates = append(uniqueCandidates, c)
		}
	}

	if len(uniqueCandidates) == 0 {
		uniqueCandidates = append(uniqueCandidates, "???")
	}

	return uniqueCandidates
}

func generateUniqueAbbreviations(pkgNames []string) map[string]string {
	abbrMap := make(map[string]string)
	usedAbbrs := make(map[string]bool)

	sortedNames := make([]string, len(pkgNames))
	copy(sortedNames, pkgNames)
	sort.Strings(sortedNames)

	candidatesMap := make(map[string][]string)
	for _, name := range sortedNames {
		candidatesMap[name] = generateAbbreviationCandidates(name)
	}

	for _, name := range sortedNames {
		candidates := candidatesMap[name]
		assigned := false

		for _, cand := range candidates {
			if !usedAbbrs[cand] {
				abbrMap[name] = cand
				usedAbbrs[cand] = true
				assigned = true
				break
			}
		}

		if !assigned {
			base := candidates[0]
			suffix := 1
			for {
				withSuffix := fmt.Sprintf("%s%d", base[:2], suffix)
				if len(withSuffix) > 3 {
					withSuffix = withSuffix[:3]
				}
				if !usedAbbrs[withSuffix] {
					abbrMap[name] = withSuffix
					usedAbbrs[withSuffix] = true
					break
				}
				suffix++
				if suffix > 99 {
					abbrMap[name] = base
					usedAbbrs[base] = true
					break
				}
			}
		}
	}

	return abbrMap
}

func getAbbreviation(name string) string {
	candidates := generateAbbreviationCandidates(name)
	if len(candidates) > 0 {
		return candidates[0]
	}
	return "???"
}

func (s *ScheduleResult) getCriticalPaths() []*CriticalPathResult {
	return s.CriticalPaths
}

func (s *ScheduleResult) RenderJSON() (string, error) {
	type jsonScheduled struct {
		Name      string `json:"name"`
		StartTime int    `json:"start_time"`
		EndTime   int    `json:"end_time"`
		Worker    int    `json:"worker"`
		BuildTime int    `json:"build_time"`
	}

	type jsonResult struct {
		Makespan        int              `json:"makespan"`
		CriticalPathLen int              `json:"critical_path_length"`
		Efficiency      float64          `json:"efficiency"`
		Workers         int              `json:"workers"`
		Schedule        []jsonScheduled  `json:"schedule"`
	}

	schedule := make([]jsonScheduled, len(s.Scheduled))
	for i, sp := range s.Scheduled {
		schedule[i] = jsonScheduled{
			Name:      sp.Name,
			StartTime: sp.StartTime,
			EndTime:   sp.EndTime,
			Worker:    sp.Worker + 1,
			BuildTime: sp.BuildTime,
		}
	}

	result := jsonResult{
		Makespan:        s.Makespan,
		CriticalPathLen: s.CriticalPathLen,
		Efficiency:      s.Efficiency,
		Workers:         s.Workers,
		Schedule:        schedule,
	}

	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (r *CriticalPathResult) RenderText() string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("\n  Component %d Critical Path (Total: %ds)\n", r.ComponentID+1, r.TotalTime))
	sb.WriteString("  ────────────────────────────────────────────\n")

	cumulative := 0
	for i, name := range r.Path {
		t := r.PackageTimes[name]
		cumulative += t
		sb.WriteString(fmt.Sprintf("  %2d. %-30s %4ds  (total: %4ds)\n", i+1, name, t, cumulative))
	}
	sb.WriteString("  ────────────────────────────────────────────\n")
	return sb.String()
}

func (b *Bottleneck) RenderText() string {
	typeIcon := map[BottleneckType]string{
		BottleneckSerial:   "🔗",
		BottleneckFanOut:   "🌳",
		BottleneckResource: "⏱️",
	}
	icon := typeIcon[b.Type]
	if icon == "" {
		icon = "⚠️"
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("  %s [%s] ", icon, strings.ToUpper(string(b.Type))))
	if b.Package != "" {
		sb.WriteString(fmt.Sprintf("Package: %s\n", b.Package))
	} else {
		sb.WriteString("\n")
	}
	sb.WriteString(fmt.Sprintf("     %s\n", b.Description))
	sb.WriteString(fmt.Sprintf("     Impact: %s\n", b.Impact))
	sb.WriteString(fmt.Sprintf("     Suggestion: %s\n", b.Suggestion))
	if len(b.AffectedPkgs) > 0 {
		sb.WriteString(fmt.Sprintf("     Affected: %s\n", strings.Join(b.AffectedPkgs, ", ")))
	}
	return sb.String()
}

func (w *WhatIfResult) RenderText() string {
	var sb strings.Builder
	sb.WriteString("\n  ────────────────────────────────────────────\n")
	sb.WriteString("  What-If Analysis Result\n")
	sb.WriteString("  ────────────────────────────────────────────\n\n")

	sb.WriteString("  Speedup Applied:\n")
	var pkgs []string
	for p := range w.Speedups {
		pkgs = append(pkgs, p)
	}
	sort.Strings(pkgs)
	for _, p := range pkgs {
		sb.WriteString(fmt.Sprintf("    - %s: %ds\n", p, w.Speedups[p]))
	}
	sb.WriteString("\n")

	sb.WriteString(fmt.Sprintf("  Original Makespan:   %ds\n", w.OriginalMakespan))
	sb.WriteString(fmt.Sprintf("  Optimized Makespan:  %ds\n", w.OptimizedMakespan))
	sb.WriteString(fmt.Sprintf("  Reduction:           %ds (%.1f%%)\n", w.Reduction, w.ReductionPercent))
	sb.WriteString(fmt.Sprintf("  Original Critical:   %ds\n", w.OriginalCritical))
	sb.WriteString(fmt.Sprintf("  Optimized Critical:  %ds\n", w.OptimizedCritical))
	sb.WriteString("\n")

	if w.Reduction > 0 {
		sb.WriteString("  ✅ Optimization achieved a meaningful reduction in build time.\n")
	} else {
		sb.WriteString("  ℹ️  The specified speedup did not reduce the overall makespan.\n")
		sb.WriteString("     The bottleneck may be in another part of the dependency graph.\n")
	}
	sb.WriteString("  ────────────────────────────────────────────\n")

	return sb.String()
}

type SavedSchedule struct {
	CriticalPaths   []SavedCriticalPath `json:"critical_paths"`
	Schedule        []SavedPackage      `json:"schedule"`
	Makespan        int                 `json:"makespan"`
	Efficiency      float64             `json:"efficiency"`
	Workers         int                 `json:"workers"`
	BuildTimesSource BuildTimesSource   `json:"build_times_source"`
	GeneratedAt     int64               `json:"generated_at"`
}

type SavedCriticalPath struct {
	ComponentID  int            `json:"component_id"`
	Path         []string       `json:"path"`
	TotalTime    int            `json:"total_time"`
	PackageTimes map[string]int `json:"package_times"`
}

type SavedPackage struct {
	Name      string `json:"name"`
	StartTime int    `json:"start_time"`
	EndTime   int    `json:"end_time"`
	Worker    int    `json:"worker"`
	BuildTime int    `json:"build_time"`
}

func SaveSchedule(schedule *ScheduleResult, criticalPaths []*CriticalPathResult, source BuildTimesSource, path string) error {
	savedCP := make([]SavedCriticalPath, len(criticalPaths))
	for i, cp := range criticalPaths {
		savedCP[i] = SavedCriticalPath{
			ComponentID:  cp.ComponentID,
			Path:         cp.Path,
			TotalTime:    cp.TotalTime,
			PackageTimes: cp.PackageTimes,
		}
	}

	savedPkgs := make([]SavedPackage, len(schedule.Scheduled))
	for i, sp := range schedule.Scheduled {
		savedPkgs[i] = SavedPackage{
			Name:      sp.Name,
			StartTime: sp.StartTime,
			EndTime:   sp.EndTime,
			Worker:    sp.Worker,
			BuildTime: sp.BuildTime,
		}
	}

	saved := SavedSchedule{
		CriticalPaths:   savedCP,
		Schedule:        savedPkgs,
		Makespan:        schedule.Makespan,
		Efficiency:      schedule.Efficiency,
		Workers:         schedule.Workers,
		BuildTimesSource: source,
		GeneratedAt:     time.Now().Unix(),
	}

	data, err := json.MarshalIndent(saved, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal schedule: %w", err)
	}

	return os.WriteFile(path, data, 0644)
}

func LoadSchedule(path string) (*SavedSchedule, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read schedule: %w", err)
	}

	var saved SavedSchedule
	if err := json.Unmarshal(data, &saved); err != nil {
		return nil, fmt.Errorf("parse schedule: %w", err)
	}

	return &saved, nil
}

type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("%s: %s", e.Field, e.Message)
}

func ValidateSchedule(saved *SavedSchedule, g *graph.Graph) []error {
	var errors []error

	if len(saved.CriticalPaths) == 0 {
		errors = append(errors, &ValidationError{
			Field:   "critical_paths",
			Message: "missing required field",
		})
	}

	if len(saved.Schedule) == 0 {
		errors = append(errors, &ValidationError{
			Field:   "schedule",
			Message: "missing required field",
		})
	}

	if saved.Makespan <= 0 {
		errors = append(errors, &ValidationError{
			Field:   "makespan",
			Message: "invalid value: must be positive",
		})
	}

	if saved.Efficiency < 0 || saved.Efficiency > 1 {
		errors = append(errors, &ValidationError{
			Field:   "efficiency",
			Message: "invalid value: must be between 0 and 1",
		})
	}

	pkgSchedule := make(map[string]*SavedPackage)
	for i := range saved.Schedule {
		sp := &saved.Schedule[i]
		pkgSchedule[sp.Name] = sp
	}

	if g != nil {
		for name, sp := range pkgSchedule {
			if deps, ok := g.AdjList[name]; ok {
				for _, dep := range deps {
					if depSP, ok := pkgSchedule[dep]; ok {
						if sp.StartTime < depSP.EndTime {
							errors = append(errors, &ValidationError{
								Field:   fmt.Sprintf("schedule[%s].start_time", name),
								Message: fmt.Sprintf("topology violation: starts at %d before dependency %s ends at %d", sp.StartTime, dep, depSP.EndTime),
							})
						}
					}
				}
			}
		}
	}

	workerSchedule := make(map[int][]*SavedPackage)
	for i := range saved.Schedule {
		sp := &saved.Schedule[i]
		workerSchedule[sp.Worker] = append(workerSchedule[sp.Worker], sp)
	}

	for worker, pkgs := range workerSchedule {
		sort.Slice(pkgs, func(i, j int) bool {
			return pkgs[i].StartTime < pkgs[j].StartTime
		})

		for i := 1; i < len(pkgs); i++ {
			prev := pkgs[i-1]
			curr := pkgs[i]
			if curr.StartTime < prev.EndTime {
				errors = append(errors, &ValidationError{
					Field:   fmt.Sprintf("worker[%d]", worker),
					Message: fmt.Sprintf("time overlap: %s ends at %d, %s starts at %d", prev.Name, prev.EndTime, curr.Name, curr.StartTime),
				})
			}
		}
	}

	return errors
}

type CompareResult struct {
	OriginalMakespan    int
	NewMakespan         int
	MakespanDiff        int
	MakespanDiffPercent float64
	OriginalEfficiency  float64
	NewEfficiency       float64
	CriticalPathChanged bool
	PackageChanges      []PackageChange
	ChangedPkgs         []string
	SignificantChanges  []string
	IsFaster            bool
	Summary             string
}

type PackageChange struct {
	Name          string
	OriginalTime  int
	NewTime       int
	Diff          int
	DiffPercent   float64
	IsSignificant bool
}

func CompareSchedules(original, new *SavedSchedule) *CompareResult {
	result := &CompareResult{
		OriginalMakespan:   original.Makespan,
		NewMakespan:        new.Makespan,
		MakespanDiff:       new.Makespan - original.Makespan,
		OriginalEfficiency: original.Efficiency,
		NewEfficiency:      new.Efficiency,
	}

	if original.Makespan > 0 {
		result.MakespanDiffPercent = float64(result.MakespanDiff) / float64(original.Makespan) * 100
	}

	result.IsFaster = result.MakespanDiff < 0

	origCP := make(map[string]bool)
	for _, cp := range original.CriticalPaths {
		for _, name := range cp.Path {
			origCP[name] = true
		}
	}

	newCP := make(map[string]bool)
	for _, cp := range new.CriticalPaths {
		for _, name := range cp.Path {
			newCP[name] = true
		}
	}

	for name := range origCP {
		if !newCP[name] {
			result.CriticalPathChanged = true
			break
		}
	}
	if !result.CriticalPathChanged {
		for name := range newCP {
			if !origCP[name] {
				result.CriticalPathChanged = true
				break
			}
		}
	}

	origPkg := make(map[string]*SavedPackage)
	for i := range original.Schedule {
		origPkg[original.Schedule[i].Name] = &original.Schedule[i]
	}

	newPkg := make(map[string]*SavedPackage)
	for i := range new.Schedule {
		newPkg[new.Schedule[i].Name] = &new.Schedule[i]
	}

	for name, orig := range origPkg {
		if curr, ok := newPkg[name]; ok {
			if orig.BuildTime != curr.BuildTime {
				diff := curr.BuildTime - orig.BuildTime
				diffPct := 0.0
				if orig.BuildTime > 0 {
					diffPct = float64(diff) / float64(orig.BuildTime) * 100
				}
				isSig := math.Abs(diffPct) > 20
				change := PackageChange{
					Name:          name,
					OriginalTime:  orig.BuildTime,
					NewTime:       curr.BuildTime,
					Diff:          diff,
					DiffPercent:   diffPct,
					IsSignificant: isSig,
				}
				result.PackageChanges = append(result.PackageChanges, change)
				result.ChangedPkgs = append(result.ChangedPkgs, name)
				if isSig {
					result.SignificantChanges = append(result.SignificantChanges, name)
				}
			}
		}
	}

	sort.Slice(result.PackageChanges, func(i, j int) bool {
		return math.Abs(result.PackageChanges[i].DiffPercent) > math.Abs(result.PackageChanges[j].DiffPercent)
	})

	result.Summary = buildCompareSummary(result)

	return result
}

func buildCompareSummary(r *CompareResult) string {
	var sb strings.Builder

	if r.IsFaster {
		sb.WriteString(fmt.Sprintf("✅ Schedule is FASTER: makespan reduced by %ds (%.1f%%)\n", -r.MakespanDiff, -r.MakespanDiffPercent))
	} else if r.MakespanDiff > 0 {
		sb.WriteString(fmt.Sprintf("❌ Schedule is SLOWER: makespan increased by %ds (%.1f%%)\n", r.MakespanDiff, r.MakespanDiffPercent))
	} else {
		sb.WriteString("⏸️  Makespan unchanged\n")
	}

	if len(r.SignificantChanges) > 0 {
		sb.WriteString(fmt.Sprintf("  %d package(s) with significant build time changes (>20%%):\n", len(r.SignificantChanges)))
		for i, name := range r.SignificantChanges {
			if i >= 5 {
				sb.WriteString(fmt.Sprintf("    ... and %d more\n", len(r.SignificantChanges)-5))
				break
			}
			for _, ch := range r.PackageChanges {
				if ch.Name == name {
					dir := "slower"
					if ch.Diff < 0 {
						dir = "faster"
					}
					sb.WriteString(fmt.Sprintf("    - %s: %ds → %ds (%s by %.1f%%)\n", name, ch.OriginalTime, ch.NewTime, dir, math.Abs(ch.DiffPercent)))
					break
				}
			}
		}
	}

	if r.CriticalPathChanged {
		sb.WriteString("  ⚠️  Critical path has changed - different packages are now bottlenecks\n")
	}

	sb.WriteString(fmt.Sprintf("  Efficiency: %.1f%% → %.1f%%\n", r.OriginalEfficiency*100, r.NewEfficiency*100))

	return sb.String()
}

func (r *CompareResult) RenderText() string {
	var sb strings.Builder

	sb.WriteString("\n  ────────────────────────────────────────────\n")
	sb.WriteString("  Schedule Comparison Result\n")
	sb.WriteString("  ────────────────────────────────────────────\n\n")

	sb.WriteString(r.Summary)
	sb.WriteString("\n")

	sb.WriteString(fmt.Sprintf("  Original Makespan:  %ds\n", r.OriginalMakespan))
	sb.WriteString(fmt.Sprintf("  New Makespan:       %ds\n", r.NewMakespan))
	sb.WriteString(fmt.Sprintf("  Difference:         %ds (%.1f%%)\n", r.MakespanDiff, r.MakespanDiffPercent))
	sb.WriteString("\n")

	if r.CriticalPathChanged {
		sb.WriteString("  Critical path: CHANGED\n")
	} else {
		sb.WriteString("  Critical path: UNCHANGED\n")
	}
	sb.WriteString("\n")

	if len(r.PackageChanges) > 0 {
		sb.WriteString("  Package Build Time Changes:\n")
		sb.WriteString("  ────────────────────────────────────────────\n")
		sb.WriteString(fmt.Sprintf("  %-20s %8s %8s %12s\n", "Package", "Original", "New", "Change"))
		sb.WriteString("  ────────────────────────────────────────────\n")
		for _, ch := range r.PackageChanges {
			marker := " "
			if ch.IsSignificant {
				marker = "*"
			}
			sign := ""
			if ch.Diff > 0 {
				sign = "+"
			}
			sb.WriteString(fmt.Sprintf(" %s%-20s %8d %8d %s%d (%6.1f%%)\n", marker, ch.Name, ch.OriginalTime, ch.NewTime, sign, ch.Diff, ch.DiffPercent))
		}
		sb.WriteString("  ────────────────────────────────────────────\n")
		sb.WriteString("  * = significant change (>20%)\n")
	}

	return sb.String()
}
