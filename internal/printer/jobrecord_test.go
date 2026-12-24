package printer

import (
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/sim"
)

// hookRecords makes p send every JobRecord to the returned channel.
func hookRecords(p *Printer) <-chan JobRecord {
	ch := make(chan JobRecord, 8)
	p.SetJobEndHook(func(r JobRecord) { ch <- r })
	return ch
}

func nextRecord(t *testing.T, ch <-chan JobRecord, what string) JobRecord {
	t.Helper()
	select {
	case r := <-ch:
		time.Sleep(30 * time.Millisecond)
		select {
		case extra := <-ch:
			t.Errorf("a second record after %s: %+v", what, extra)
		default:
		}
		return r
	case <-time.After(waitTimeout):
		t.Fatalf("no job record after %s", what)
	}
	return JobRecord{}
}

func checkRecord(t *testing.T, r JobRecord, p *Printer, want JobState, file, source string) {
	t.Helper()
	if r.Printer != p.name || r.State != want || r.File != file || r.Source != source {
		t.Errorf("record %+v; want printer %q, state %q, file %q, source %q", r, p.name, want, file, source)
	}
	if r.Started.IsZero() || r.Ended.Before(r.Started) {
		t.Errorf("record times %v .. %v", r.Started, r.Ended)
	}
}

func TestJobRecordFinished(t *testing.T) {
	sp := sim.New(fast)
	p, ch := startIdle(t, sp, &recorder{}, testTiming)
	recs := hookRecords(p)
	if err := p.StartJob(writeGcode(t, moves(20)), JobName("a/b.gcode"), JobSource("browser")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "the job to finish", jobIn(JobFinished))
	checkRecord(t, nextRecord(t, recs, "finish"), p, JobFinished, "a/b.gcode", "browser")
}

func TestJobRecordCancelled(t *testing.T) {
	src := moves(150)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt(commands(src)[49], func() { sp.Busy(300*time.Millisecond, "") })
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	recs := hookRecords(p)
	if err := p.StartJob(writeGcode(t, src), JobSource("prusaslicer")); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	if err := p.Cancel(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "idle", inState(StateIdle))
	r := nextRecord(t, recs, "cancel")
	checkRecord(t, r, p, JobCancelled, r.File, "prusaslicer")
}

func TestJobRecordInterruptedWhenLinkLost(t *testing.T) {
	src := moves(150)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt(commands(src)[49], nil)
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	recs := hookRecords(p)
	if err := p.StartJob(writeGcode(t, src), JobSource("browser")); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	sp.Disconnect()
	waitFor(t, ch, "connection_lost", inState(StateConnectionLost))
	r := nextRecord(t, recs, "the link was lost")
	checkRecord(t, r, p, JobInterrupted, r.File, "browser")
}

func TestJobRecordFailed(t *testing.T) {
	src := moves(100)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, frozen := signalAt(commands(src)[50], func() { sp.Freeze() })
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	recs := hookRecords(p)
	if err := p.StartJob(writeGcode(t, src), JobSource("browser")); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, frozen, "the freeze")
	waitFor(t, ch, "the job to fail", jobIn(JobFailed))
	r := nextRecord(t, recs, "the failure")
	checkRecord(t, r, p, JobFailed, r.File, "browser")
}

// A print from the printer's own SD card is recorded too, without a file
// name, as source "sd".
func TestJobRecordSDPrint(t *testing.T) {
	sp := sim.New(fast)
	sp.SetSDPrint(250, 1000)
	p, ch := start(t, sp.Open, sdTiming())
	recs := hookRecords(p)
	waitFor(t, ch, "sd_printing", inState(StateSDPrinting))
	sp.SetSDPrint(0, 0)
	waitFor(t, ch, "idle", inState(StateIdle))
	checkRecord(t, nextRecord(t, recs, "the SD print ended"), p, JobFinished, "", "sd")
}
