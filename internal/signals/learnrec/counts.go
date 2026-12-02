package learnrec

import "sync/atomic"

// ReadCounter counts how much of a recording the process reads while it is
// installed (CountReads): Checked is the times a line or a value was checked
// as JSON, Decoded the values decoded into a type. It is a test hook: with
// none installed, which is always so outside a test, a read costs one atomic
// load of a pointer no one writes, and nothing is counted.
type ReadCounter struct {
	checked, decoded atomic.Int64
}

// ReadCounts is what a ReadCounter counted.
type ReadCounts struct {
	Checked, Decoded int64
}

// Counts is what c counted so far.
func (c *ReadCounter) Counts() ReadCounts {
	return ReadCounts{Checked: c.checked.Load(), Decoded: c.decoded.Load()}
}

// readCounter is the counter installed, nil for none.
var readCounter atomic.Pointer[ReadCounter]

// CountReads installs a new counter, which counts every read in the process
// until stop is called, and returns it. A test calls it around one read; it
// counts every reader in the process, so such a test must not run beside
// another that reads a recording.
func CountReads() (c *ReadCounter, stop func()) {
	c = &ReadCounter{}
	readCounter.Store(c)
	return c, func() { readCounter.CompareAndSwap(c, nil) }
}

// countChecked counts a check as JSON, where a counter is installed.
func countChecked() {
	if c := readCounter.Load(); c != nil {
		c.checked.Add(1)
	}
}

// countDecoded counts a value decoded, where a counter is installed.
func countDecoded() {
	if c := readCounter.Load(); c != nil {
		c.decoded.Add(1)
	}
}
