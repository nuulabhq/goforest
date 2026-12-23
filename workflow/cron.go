// Package workflow provides cron scheduling for workflows.
package workflow

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/trace"
)

// Cron manages scheduled workflow executions. It checks schedules once per
// second, so a run starts within about a second of its scheduled time.
type Cron struct {
	engine    *Engine
	schedules map[string]*Schedule
	stop      chan struct{}
	running   bool
	mu        sync.RWMutex
}

// Schedule represents a cron schedule.
type Schedule struct {
	ID           string
	WorkflowName string
	Expression   string
	Input        map[string]any
	Enabled      bool
	LastRun      time.Time
	NextRun      time.Time
	parsed       *CronExpression
}

// NewCron creates a new cron scheduler.
func NewCron(engine *Engine) *Cron {
	return &Cron{
		engine:    engine,
		schedules: make(map[string]*Schedule),
		stop:      make(chan struct{}),
	}
}

// Add adds a scheduled workflow. Invalid expressions, and expressions that
// can never match (such as "0 0 30 2 *"), are rejected.
//
// An "@every <duration>" schedule is anchored at the time it is added (or
// re-enabled): it first fires one interval after Add, then every interval.
func (c *Cron) Add(id, workflowName, expression string, input map[string]any) error {
	parsed, err := ParseCron(expression)
	if err != nil {
		return fmt.Errorf("invalid cron expression: %w", err)
	}
	next := parsed.Next(time.Now())
	if next.IsZero() {
		return fmt.Errorf("invalid cron expression: %q never matches", expression)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.schedules[id] = &Schedule{
		ID:           id,
		WorkflowName: workflowName,
		Expression:   expression,
		Input:        input,
		Enabled:      true,
		parsed:       parsed,
		NextRun:      next,
	}
	return nil
}

// Remove removes a scheduled workflow.
func (c *Cron) Remove(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.schedules, id)
}

// Enable enables a schedule. "@every" schedules are re-anchored at this time.
func (c *Cron) Enable(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s, ok := c.schedules[id]; ok {
		s.Enabled = true
		s.NextRun = s.parsed.Next(time.Now())
	}
}

// Disable disables a schedule.
func (c *Cron) Disable(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s, ok := c.schedules[id]; ok {
		s.Enabled = false
	}
}

// List returns copies of all schedules.
func (c *Cron) List() []*Schedule {
	c.mu.RLock()
	defer c.mu.RUnlock()

	schedules := make([]*Schedule, 0, len(c.schedules))
	for _, s := range c.schedules {
		cp := *s
		schedules = append(schedules, &cp)
	}
	return schedules
}

// Start starts the cron scheduler.
func (c *Cron) Start(ctx context.Context) {
	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return
	}
	c.running = true
	c.stop = make(chan struct{})
	stop := c.stop
	c.mu.Unlock()

	go c.run(ctx, stop)
}

// Stop stops the cron scheduler.
func (c *Cron) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.running {
		close(c.stop)
		c.running = false
	}
}

func (c *Cron) run(ctx context.Context, stop chan struct{}) {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case now := <-ticker.C:
			c.checkSchedules(ctx, now)
		}
	}
}

func (c *Cron) checkSchedules(ctx context.Context, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, schedule := range c.schedules {
		if !schedule.Enabled || schedule.NextRun.IsZero() {
			// A zero NextRun means the expression never matches again: never fire.
			continue
		}
		if now.Before(schedule.NextRun) {
			continue
		}

		inputCopy := make(map[string]any, len(schedule.Input)+2)
		for k, v := range schedule.Input {
			inputCopy[k] = v
		}
		inputCopy["_cron_schedule_id"] = schedule.ID
		inputCopy["_cron_triggered_at"] = now

		go c.triggerWorkflow(ctx, schedule.ID, schedule.WorkflowName, inputCopy)

		schedule.LastRun = now
		schedule.NextRun = schedule.advance(now)
	}
}

// advance computes the next run after a run fired at now.
func (s *Schedule) advance(now time.Time) time.Time {
	if every := s.parsed.Interval(); every > 0 {
		// Stay on the grid anchored at Add/Enable; skip missed ticks.
		missed := now.Sub(s.NextRun)/every + 1
		return s.NextRun.Add(missed * every)
	}
	return s.parsed.Next(now)
}

// triggerWorkflow starts one scheduled run. The run's workflow span carries
// trigger=cron and cron_schedule_id; a trigger that fails to start is
// recorded as an error span of its own.
func (c *Cron) triggerWorkflow(ctx context.Context, scheduleID, workflowName string, input map[string]any) {
	if _, err := c.engine.Start(ctx, workflowName, input); err != nil {
		if trace.Enabled(ctx) {
			_, span := trace.Start(ctx, trace.KindInternal, "cron "+workflowName, trace.WithAttrs(map[string]any{
				"trigger": "cron", "cron_schedule_id": scheduleID, trace.AttrWorkflow: workflowName,
			}))
			span.End(err)
		}
		fmt.Printf("Cron: failed to start workflow %s: %v\n", workflowName, err)
	}
}

// ============ Cron Expression Parser ============

// CronExpression represents a parsed cron expression or "@every" interval.
type CronExpression struct {
	minute     []int // 0-59
	hour       []int // 0-23
	dayOfMonth []int // 1-31
	month      []int // 1-12
	dayOfWeek  []int // 0-6 (Sunday = 0)
	every      time.Duration
}

// Interval returns the "@every" interval, or 0 for calendar expressions.
func (c *CronExpression) Interval() time.Duration { return c.every }

var monthNames = map[string]int{
	"JAN": 1, "FEB": 2, "MAR": 3, "APR": 4, "MAY": 5, "JUN": 6,
	"JUL": 7, "AUG": 8, "SEP": 9, "OCT": 10, "NOV": 11, "DEC": 12,
}

var dayNames = map[string]int{
	"SUN": 0, "MON": 1, "TUE": 2, "WED": 3, "THU": 4, "FRI": 5, "SAT": 6,
}

// maxDaysInMonth is the most days a month can have (February counts 29).
var maxDaysInMonth = [13]int{0, 31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}

// ParseCron parses a cron expression.
//
// Format: minute hour day-of-month month day-of-week. Each field accepts
// "*", values, ranges "a-b", lists "a,b", and steps "*/n", "a-b/n" and "a/n"
// (from a to the field maximum). Months accept JAN-DEC and days of week
// SUN-SAT (case-insensitive); day-of-week 7 is Sunday.
//
// Standard cron day matching: when both day-of-month and day-of-week are
// restricted (neither covers its full range), a day matches if EITHER field
// matches. Otherwise both must match.
//
// Macros: @yearly, @annually, @monthly, @weekly, @daily, @midnight, @hourly,
// and "@every <Go duration>" (at least 1s; exact interval, see Cron.Add).
//
// Expressions that can never match (for example "0 0 30 2 *") return an error.
func ParseCron(expression string) (*CronExpression, error) {
	expression = strings.TrimSpace(expression)
	switch strings.ToLower(expression) {
	case "@yearly", "@annually":
		expression = "0 0 1 1 *"
	case "@monthly":
		expression = "0 0 1 * *"
	case "@weekly":
		expression = "0 0 * * 0"
	case "@daily", "@midnight":
		expression = "0 0 * * *"
	case "@hourly":
		expression = "0 * * * *"
	}

	if strings.HasPrefix(strings.ToLower(expression), "@every ") {
		return parseEvery(strings.TrimSpace(expression[len("@every "):]))
	}

	parts := strings.Fields(expression)
	if len(parts) != 5 {
		return nil, fmt.Errorf("expected 5 fields, got %d", len(parts))
	}

	expr := &CronExpression{}
	var err error

	if expr.minute, err = parseField(parts[0], 0, 59, nil); err != nil {
		return nil, fmt.Errorf("minute: %w", err)
	}
	if expr.hour, err = parseField(parts[1], 0, 23, nil); err != nil {
		return nil, fmt.Errorf("hour: %w", err)
	}
	if expr.dayOfMonth, err = parseField(parts[2], 1, 31, nil); err != nil {
		return nil, fmt.Errorf("day of month: %w", err)
	}
	if expr.month, err = parseField(parts[3], 1, 12, monthNames); err != nil {
		return nil, fmt.Errorf("month: %w", err)
	}
	dow, err := parseField(parts[4], 0, 7, dayNames)
	if err != nil {
		return nil, fmt.Errorf("day of week: %w", err)
	}
	expr.dayOfWeek = normalizeDow(dow)

	if err := expr.checkSatisfiable(); err != nil {
		return nil, err
	}
	return expr, nil
}

func normalizeDow(values []int) []int {
	seen := map[int]bool{}
	out := make([]int, 0, len(values))
	for _, v := range values {
		if v == 7 {
			v = 0
		}
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Ints(out)
	return out
}

func (c *CronExpression) domRestricted() bool { return len(c.dayOfMonth) < 31 }
func (c *CronExpression) dowRestricted() bool { return len(c.dayOfWeek) < 7 }

// checkSatisfiable rejects expressions whose day-of-month never occurs in any
// of the selected months (only possible when day-of-week is unrestricted).
func (c *CronExpression) checkSatisfiable() error {
	if !c.domRestricted() || c.dowRestricted() {
		return nil
	}
	for _, m := range c.month {
		if c.dayOfMonth[0] <= maxDaysInMonth[m] {
			return nil
		}
	}
	return fmt.Errorf("expression never matches: day of month %v never occurs in month(s) %v", c.dayOfMonth, c.month)
}

func parseEvery(duration string) (*CronExpression, error) {
	d, err := time.ParseDuration(duration)
	if err != nil {
		return nil, fmt.Errorf("invalid duration: %w", err)
	}
	if d < time.Second {
		return nil, fmt.Errorf("duration must be at least 1s")
	}
	return &CronExpression{every: d}, nil
}

func parseValue(s string, names map[string]int) (int, error) {
	if names != nil {
		if v, ok := names[strings.ToUpper(s)]; ok {
			return v, nil
		}
	}
	return strconv.Atoi(s)
}

func parseField(field string, min, max int, names map[string]int) ([]int, error) {
	seen := map[int]bool{}
	var values []int

	for _, part := range strings.Split(field, ",") {
		if part == "" {
			return nil, fmt.Errorf("empty list element in %q", field)
		}
		rangePart, stepPart, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepPart)
			if err != nil {
				return nil, err
			}
			if n <= 0 {
				return nil, fmt.Errorf("invalid step %d: must be positive", n)
			}
			step = n
		}

		var start, end int
		switch {
		case rangePart == "*":
			start, end = min, max
		case strings.Contains(rangePart, "-"):
			bounds := strings.Split(rangePart, "-")
			if len(bounds) != 2 {
				return nil, fmt.Errorf("invalid range: %s", rangePart)
			}
			var err error
			if start, err = parseValue(bounds[0], names); err != nil {
				return nil, err
			}
			if end, err = parseValue(bounds[1], names); err != nil {
				return nil, err
			}
			if start > end {
				return nil, fmt.Errorf("invalid range %s: start > end", rangePart)
			}
			if start < min || end > max {
				return nil, fmt.Errorf("range %s out of bounds [%d, %d]", rangePart, min, max)
			}
		default:
			v, err := parseValue(rangePart, names)
			if err != nil {
				return nil, err
			}
			if v < min || v > max {
				return nil, fmt.Errorf("value %d out of range [%d, %d]", v, min, max)
			}
			start, end = v, v
			if hasStep {
				end = max // "a/n" means a, a+n, ... up to the maximum
			}
		}

		for i := start; i <= end; i += step {
			if !seen[i] {
				seen[i] = true
				values = append(values, i)
			}
		}
	}

	sort.Ints(values)
	return values, nil
}

// maxSearchDays bounds Next: nine years covers the longest gap between
// February 29ths (eight years, around 2100).
const maxSearchDays = 9 * 366

// Next returns the next time strictly after from (at minute resolution) that
// matches the expression, in from's location, or the zero time if none
// exists within nine years. For an "@every" expression it returns
// from + interval.
func (c *CronExpression) Next(from time.Time) time.Time {
	if c.every > 0 {
		return from.Add(c.every)
	}

	loc := from.Location()
	t := time.Date(from.Year(), from.Month(), from.Day(), from.Hour(), from.Minute(), 0, 0, loc).Add(time.Minute)
	y, m, d := t.Date()

	for i := 0; i < maxSearchDays; i++ {
		day := time.Date(y, m, d+i, 0, 0, 0, 0, loc)
		if !contains(c.month, int(day.Month())) || !c.dayMatches(day) {
			continue
		}
		for _, h := range c.hour {
			for _, mi := range c.minute {
				cand := time.Date(day.Year(), day.Month(), day.Day(), h, mi, 0, 0, loc)
				if cand.Hour() != h || cand.Minute() != mi || cand.Day() != day.Day() {
					continue // skipped by a DST transition
				}
				if cand.Before(t) {
					continue
				}
				return cand
			}
		}
	}

	return time.Time{}
}

func (c *CronExpression) dayMatches(t time.Time) bool {
	domMatch := contains(c.dayOfMonth, t.Day())
	dowMatch := contains(c.dayOfWeek, int(t.Weekday()))
	if c.domRestricted() && c.dowRestricted() {
		return domMatch || dowMatch
	}
	return domMatch && dowMatch
}

func contains(values []int, v int) bool {
	for _, val := range values {
		if val == v {
			return true
		}
	}
	return false
}

// ============ Schedule Helpers ============

// Every creates an "@every" schedule that runs at exactly this interval,
// anchored at the time the schedule is added (for example
// Every(90*time.Minute) runs every hour and a half).
func Every(duration time.Duration) string {
	return fmt.Sprintf("@every %s", duration)
}

// At creates a schedule for a specific time (daily).
func At(hour, minute int) string {
	return fmt.Sprintf("%d %d * * *", minute, hour)
}

// Daily creates a schedule that runs daily at midnight.
func Daily() string {
	return "@daily"
}

// Hourly creates a schedule that runs every hour.
func Hourly() string {
	return "@hourly"
}

// Weekly creates a schedule that runs weekly on Sunday.
func Weekly() string {
	return "@weekly"
}

// Monthly creates a schedule that runs monthly on the 1st.
func Monthly() string {
	return "@monthly"
}

// Weekdays creates a schedule that runs on weekdays at the given time.
func Weekdays(hour, minute int) string {
	return fmt.Sprintf("%d %d * * 1-5", minute, hour)
}

// Weekends creates a schedule that runs on weekends at the given time.
func Weekends(hour, minute int) string {
	return fmt.Sprintf("%d %d * * 0,6", minute, hour)
}
