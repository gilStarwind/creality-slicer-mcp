package gcodeinfo

import (
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strings"
)

// Names of the time that no ;TYPE: feature covers.
const (
	TimeTravel  = "Travel"
	TimeRetract = "Retraction" // with the wipes and the priming after it
	TimeChange  = "Filament change"
	TimeWait    = "Waiting"
	TimeStart   = "Start, end and custom G-code"
	TimeChamber = "Chamber heating"
	TimeOther   = "Other"
)

// FeatureTime is the printing time of one feature.
type FeatureTime struct {
	Feature string
	Seconds float64
	LenMM   float64         // path length in the plane, mm
	E       map[int]float64 // filament printed per tool, mm
}

const (
	axX = iota
	axY
	axZ
	axE
)

// limits are the machine limits a move is held to.
type limits struct {
	speed, accel, jerk     [4]float64
	print, retract, travel float64 // acceleration by kind of move
}

// block is one move of the motion planner.
type block struct {
	dist, accel         float64
	cruise, entry, exit float64
	maxEntry, safe      float64
	axis                [4]float64 // speed per axis at the start
	leave               [4]float64 // and at the end
	bucket              int
}

// timer replays moves the way the slicer's own estimate does (GCodeProcessor's
// TimeMachine): speeds, accelerations and the jerk between two moves, with a
// look ahead over the moves that follow.
type timer struct {
	lim     limits
	blocks  []block
	prev    block
	seconds []float64
}

const (
	lookAhead  = 256
	blockBatch = 4096
)

// step is what a move does: the travel per axis, and for an arc its length in the
// plane and the directions in which it starts and ends.
type step struct {
	d       [4]float64
	arc     float64
	in, out [2]float64
}

func (t *timer) add(s step, feed float64, bucket int) {
	d := s.d
	flat := math.Hypot(d[axX], d[axY])
	if s.arc > 0 {
		flat = s.arc
	}
	dist := math.Hypot(flat, d[axZ])
	accel := t.lim.print
	switch {
	case dist == 0:
		dist, accel = math.Abs(d[axE]), t.lim.retract
	case d[axE] == 0:
		accel = t.lim.travel
	}
	if dist == 0 || feed <= 0 {
		return
	}
	b := block{dist: dist, bucket: bucket}
	factor := 1.0
	for i, v := range d {
		if s.arc > 0 && i < axZ { // the largest part any axis can have
			v = s.arc
		}
		b.axis[i] = feed * v / dist
		if a := math.Abs(b.axis[i]); a > 0 && t.lim.speed[i] > 0 {
			factor = min(factor, t.lim.speed[i]/a)
		}
		if a := accel * math.Abs(v) / dist; t.lim.accel[i] > 0 && a > t.lim.accel[i] {
			accel = t.lim.accel[i] * dist / math.Abs(v)
		}
	}
	b.cruise, b.accel = feed*factor, max(accel, 1)
	b.safe = b.cruise
	for i := range b.axis {
		b.axis[i] *= factor
		if j := t.lim.jerk[i]; math.Abs(b.axis[i]) > j {
			b.safe = min(b.safe, j)
		}
	}
	b.leave = b.axis
	if s.arc > 0 {
		for i := range s.in {
			b.axis[i], b.leave[i] = b.cruise*s.in[i], b.cruise*s.out[i]
		}
	}
	junction := b.safe
	if p := &t.prev; p.cruise > 0 {
		junction = min(p.cruise, b.cruise)
		small := junction / max(p.cruise, b.cruise)
		f, limited := 1.0, false
		for i := range b.axis {
			out, in := p.leave[i], b.axis[i]
			if p.cruise > b.cruise {
				out *= small
			} else {
				in *= small
			}
			if limited {
				out *= f
				in *= f
			}
			var j float64
			if out > in {
				if in > 0 || out < 0 {
					j = out - in
				} else {
					j = max(out, -in)
				}
			} else if in < 0 || out > 0 {
				j = in - out
			} else {
				j = max(-out, in)
			}
			if j > t.lim.jerk[i] {
				f *= t.lim.jerk[i] / j
				limited = true
			}
		}
		junction *= f
		if p.safe > 0.99*junction && b.safe > 0.99*junction {
			junction = b.safe
		}
	}
	b.maxEntry = junction
	b.entry = min(junction, math.Sqrt(b.safe*b.safe+2*b.accel*b.dist))
	t.prev = b
	t.blocks = append(t.blocks, b)
	if len(t.blocks) >= blockBatch {
		t.plan(lookAhead)
	}
}

// stop ends the look ahead: the printer comes to rest here.
func (t *timer) stop() {
	t.plan(0)
	t.prev = block{}
}

func (t *timer) wait(seconds float64, bucket int) {
	t.stop()
	if seconds > 0 {
		t.seconds[bucket] += min(seconds, 24*3600)
	}
}

// plan works out the speeds and books the time of all blocks but the last keep.
func (t *timer) plan(keep int) {
	bs := t.blocks
	n := len(bs)
	if n == 0 {
		return
	}
	next := bs[n-1].safe
	for i := n - 1; i >= 0; i-- {
		b := &bs[i]
		if i > 0 { // the first entry is settled
			b.entry = min(b.maxEntry, math.Sqrt(next*next+2*b.accel*b.dist))
		}
		next = b.entry
	}
	for i := 0; i+1 < n; i++ {
		b := &bs[i]
		if reach := math.Sqrt(b.entry*b.entry + 2*b.accel*b.dist); bs[i+1].entry > reach {
			bs[i+1].entry = reach
		}
	}
	done := max(n-keep, 0)
	for i := 0; i < done; i++ {
		b := &bs[i]
		out := b.safe
		if i+1 < n {
			out = bs[i+1].entry
		}
		t.seconds[b.bucket] += trapezoid(b.dist, b.accel, b.entry, b.cruise, out)
	}
	t.blocks = append(t.blocks[:0], bs[done:]...)
}

// trapezoid is the time to cover dist from speed in to speed out, reaching at
// most cruise.
func trapezoid(dist, a, in, cruise, out float64) float64 {
	up := max(cruise*cruise-in*in, 0) / (2 * a)
	down := max(cruise*cruise-out*out, 0) / (2 * a)
	if up+down <= dist {
		return math.Abs(cruise-in)/a + math.Abs(cruise-out)/a + (dist-up-down)/cruise
	}
	peak := math.Sqrt(max((2*a*dist+in*in+out*out)/2, 0))
	peak = max(peak, in, out)
	return (peak-in)/a + (peak-out)/a
}

// timeSplit adds up the replayed moves under the name of what they are for.
type timeSplit struct {
	timer
	out   []FeatureTime
	index map[string]int
	clock clock
	// change is the time of one filament change by the machine settings, 0 when the
	// file does not state it.
	change float64
}

func (t *timeSplit) bucket(name string) int {
	i, ok := t.index[name]
	if !ok {
		i = len(t.out)
		t.index[name] = i
		t.out = append(t.out, FeatureTime{Feature: name, E: map[int]float64{}})
		t.seconds = append(t.seconds, 0)
	}
	return i
}

// FeatureTimes splits the printing time of a sliced file over its features, the
// longest first. The slicer writes only the total, so the moves are replayed the
// way its own estimate works and the result is fitted to its times: per layer
// where the file has them, then to the total. sum is the file's own
// summary, with the machine limits and the total.
//
// Checked against the layer times of 26 K2 and K2 Plus files (7.3 and 8.0): the
// features that print come out within a few percent; retractions, a small part of
// a print, about a quarter too short.
func FeatureTimes(path string, sum Summary) ([]FeatureTime, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	num := func(key string, def float64) float64 {
		if v, err := sum.Config.Floats(key, ','); err == nil && len(v) > 0 && v[0] > 0 {
			return v[0]
		}
		return def
	}
	t := &timeSplit{index: map[string]int{}}
	for i, a := range []string{"x", "y", "z", "e"} {
		t.lim.speed[i] = num("machine_max_speed_"+a, 0)
		t.lim.accel[i] = num("machine_max_acceleration_"+a, 0)
		t.lim.jerk[i] = num("machine_max_jerk_"+a, 10)
	}
	t.lim.print = num("machine_max_acceleration_extruding", 1500)
	t.lim.retract = num("machine_max_acceleration_retracting", 1500)
	t.lim.travel = num("machine_max_acceleration_travel", t.lim.print)
	t.change = num("machine_load_filament_time", 0) + num("machine_unload_filament_time", 0)

	st := newMotionState()
	tool, inFlush := -1, false
	// place is where the time of something that is not printing goes: name, or the
	// start and end G-code or the filament change it is part of.
	place := func(name string) string {
		switch {
		case st.Feature == "" || st.Feature == "Custom":
			return TimeStart
		case inFlush:
			return TimeChange
		}
		return name
	}
	lr := newLineReader(f, 0)
	for {
		line, _, _, err := lr.next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if line = trimSpace(line); len(line) == 0 {
			continue
		}
		before := st
		move, _ := st.apply(line)
		switch line[0] {
		case ';':
			switch {
			case hasPrefix(line, elapsedTag):
				if v, ok := parseFloat(trimSpace(line[len(elapsedTag):])); ok {
					t.clock.next = v
				}
			case hasPrefix(line, ";LAYER_CHANGE"):
				// Only the last time before a layer change is one: those in between
				// are shares of a layer.
				t.mark()
			case hasPrefix(line, "; FLUSH_START"):
				inFlush = true
			case hasPrefix(line, "; FLUSH_END"):
				inFlush = false
			}
		case 'S':
			if hasPrefix(line, "SET_VELOCITY_LIMIT") {
				velocityLimit(string(line), &t.lim)
			}
		case 'M':
			switch string(firstWord(line)) {
			case "M204":
				accelLimit(line, &t.lim)
			case "M141", "M191":
				eachWord(stripComment(line), func(l byte, v float64) {
					if l == 'S' && v > 0 {
						t.clock.heats = 2
					}
				})
			}
		case 'T':
			if _, ok := parseUint(firstWord(line)[1:]); !ok {
				break // a macro such as TIMELAPSE_START
			}
			if tool >= 0 && st.Tool != tool { // the slicer counts nothing for the first load
				t.wait(t.change, t.bucket(TimeChange))
				t.clock.changes = true
			}
			tool = st.Tool
		case 'G':
			switch string(firstWord(line)) {
			case "G4", "G04":
				eachWord(stripComment(line), func(l byte, v float64) {
					switch l {
					case 'S':
						t.wait(v, t.bucket(place(TimeWait)))
					case 'P':
						t.wait(v/1000, t.bucket(place(TimeWait)))
					}
				})
			case "G0", "G1", "G2", "G3", "G00", "G01", "G02", "G03":
				d := [4]float64{st.X - before.X, st.Y - before.Y, st.Z - before.Z, st.E - before.E}
				mv := step{d: d}
				if move.Arc {
					mv = arcStep(d, move)
				}
				mm := math.Hypot(d[axX], d[axY])
				if mv.arc > 0 {
					mm = mv.arc
				}
				name := st.Feature
				switch {
				case d[axE] > 0 && mm > 0:
					name = place(name)
				case d[axE] != 0:
					name = place(TimeRetract)
				default:
					name = place(TimeTravel)
				}
				i := t.bucket(name)
				if d[axE] > 0 && mm > 0 {
					t.out[i].E[st.Tool] += d[axE]
				}
				t.out[i].LenMM += mm
				t.add(mv, st.Feed/60, i)
			}
		}
	}
	t.mark()
	t.finish(float64(sum.TimeSeconds))
	var out []FeatureTime
	for i, ft := range t.out {
		ft.Seconds = t.seconds[i]
		s := ft.Seconds + ft.LenMM
		for _, mm := range ft.E {
			s += mm
		}
		if math.IsNaN(s) || math.IsInf(s, 0) {
			return nil, fmt.Errorf("gcodeinfo: %s has moves out of any range", path)
		}
		if ft.Seconds > 0 {
			out = append(out, ft)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Seconds > out[j].Seconds })
	return out, nil
}

func velocityLimit(line string, l *limits) {
	for _, w := range strings.Fields(line)[1:] {
		k, val, _ := strings.Cut(w, "=")
		v, ok := parseFloat([]byte(val))
		if !ok {
			continue
		}
		switch k {
		case "ACCEL":
			l.print, l.travel = v, v
		case "SQUARE_CORNER_VELOCITY":
			l.jerk[axX], l.jerk[axY] = v, v
		case "VELOCITY":
			l.speed[axX], l.speed[axY] = v, v
		}
	}
}

func accelLimit(line []byte, l *limits) {
	eachWord(stripComment(line), func(c byte, v float64) {
		switch c {
		case 'S':
			l.print, l.travel = v, v
		case 'P':
			l.print = v
		case 'R':
			l.retract = v
		case 'T':
			l.travel = v
		}
	})
}

const (
	// elapsedTag is the slicer's clock in the G-code.
	elapsedTag = ";TIME_ELAPSED:"
	// A layer whose time is off by more than both of these has time that its moves
	// do not explain, more than an inexact replay.
	unexplainedS    = 30
	unexplainedPart = 0.2
)

// clock is the slicer's own time, read along the file.
type clock struct {
	next float64   // the last time read
	last float64   // the time at the last fit
	base []float64 // the seconds per bucket at the last fit
	// heats counts down the fits in which the slicer may book the heating of the
	// chamber: the one with the command and the next.
	heats   int
	changes bool // a filament change since the last fit
}

// mark fits the moves since the last mark to the slicer's clock.
func (t *timeSplit) mark() {
	if t.clock.next <= t.clock.last {
		return
	}
	t.stop()
	if t.fit(t.clock.next - t.clock.last) {
		t.clock.last = t.clock.next
	}
}

// fit makes the time since the last fit come to real seconds. Time that the moves
// do not explain goes to what caused it (heating the chamber, a filament change
// whose time the file does not state); the rest is scaled. It fails when the time
// is far too short: the slicer books a filament change a layer late, so the two
// layers are fitted together.
func (t *timeSplit) fit(real float64) bool {
	c := &t.clock
	mine := 0.0
	for i, v := range t.seconds {
		mine += v - c.at(i)
	}
	if mine <= 0 || real <= 0 || mine-real > max(unexplainedS, unexplainedPart*mine) {
		return false
	}
	name, part := TimeOther, 0.5 // without a cause it takes more to say so
	switch {
	case c.heats > 0 && (!c.changes || t.change > 0):
		name, part = TimeChamber, unexplainedPart
	case c.changes:
		name, part = TimeChange, unexplainedPart
	}
	over := 0.0
	if real-mine > max(unexplainedS, part*mine) {
		over = real - mine
	}
	k := (real - over) / mine
	for i, v := range t.seconds {
		t.seconds[i] = c.at(i) + (v-c.at(i))*k
	}
	if over > 0 {
		i := t.bucket(name)
		t.seconds[i] += over
	}
	c.heats, c.changes = max(c.heats-1, 0), false
	c.base = append(c.base[:0], t.seconds...)
	return true
}

// at is the seconds of a bucket at the last fit.
func (c *clock) at(i int) float64 {
	if i < len(c.base) {
		return c.base[i]
	}
	return 0
}

// finish makes the sum the total of the file, the time every other reply shows.
// That total is not always the end of the clock: it leaves out a chamber heated
// before the print, and for the K2 the clock leaves out part of each change.
func (t *timeSplit) finish(total float64) {
	t.stop()
	if total <= 0 {
		return
	}
	if t.clock.last == 0 { // a file without the clock
		t.fit(total)
	}
	sum := 0.0
	for _, v := range t.seconds {
		sum += v
	}
	least := max(unexplainedS, unexplainedPart*sum)
	if i, ok := t.index[TimeChamber]; ok && sum-total > unexplainedS {
		less := min(sum-total, t.seconds[i])
		if t.seconds[i]-less < unexplainedS { // what is left is rounding
			less = t.seconds[i]
		}
		t.seconds[i] -= less
		sum -= less
	}
	if i, ok := t.index[TimeChange]; ok && total-sum > least {
		t.seconds[i] += total - sum
		sum = total
	}
	if sum <= 0 {
		return
	}
	for i := range t.seconds {
		t.seconds[i] *= total / sum
	}
}

// arcStep is an arc move: I and J give its centre from the start, P the number of
// turns it makes at most.
func arcStep(d [4]float64, m Move) step {
	r := math.Hypot(m.I, m.J)
	if r == 0 {
		return step{d: d}
	}
	sx, sy := -m.I, -m.J // from the centre to the start and the end
	ex, ey := d[axX]-m.I, d[axY]-m.J
	angle := math.Atan2(sx*ey-sy*ex, sx*ex+sy*ey)
	turn := 1.0
	if m.Clockwise {
		angle, turn = -angle, -1
	}
	if angle <= 1e-9 { // back at the start: a full circle
		angle += 2 * math.Pi
	}
	if m.P > 1 {
		angle += 2 * math.Pi * (math.Floor(m.P) - 1)
	}
	re := max(math.Hypot(ex, ey), 1e-9)
	return step{d: d, arc: r * angle,
		in:  [2]float64{-sy / r * turn, sx / r * turn},
		out: [2]float64{-ey / re * turn, ex / re * turn}}
}
