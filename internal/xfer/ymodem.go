package xfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// YMODEM control bytes.
const (
	ySOH = 0x01 // a 128-byte block follows
	ySTX = 0x02 // a 1024-byte block follows
	yEOT = 0x04
	yACK = 0x06
	yNAK = 0x15
	yCAN = 0x18
	yCRC = 'C' // the receiver asks for blocks with a CRC
	yPad = 0x1A
)

func yBlock(seq int, data []byte, size int) []byte {
	lead := byte(ySTX)
	if size == 128 {
		lead = ySOH
	}
	p := make([]byte, 0, size+5)
	p = append(p, lead, byte(seq), ^byte(seq))
	p = append(p, data...)
	for len(p) < size+3 {
		p = append(p, yPad)
	}
	crc := crc16(p[3:])
	return append(p, byte(crc>>8), byte(crc))
}

// yHeader is block 0: the file name and its size.
func yHeader(name string, size int) []byte {
	d := make([]byte, 128)
	if name != "" {
		n := copy(d, name)
		copy(d[n+1:], strconv.Itoa(size))
	}
	return yBlock(0, d, 128)
}

type ySender struct {
	ctx context.Context
	l   Link
}

// wait reads until one of the wanted bytes arrives. Two CAN in a row end
// the transfer.
func (y *ySender) wait(timeout func() error, want ...byte) (byte, error) {
	cans := 0
	for {
		b, err := y.l.Next(y.ctx, replyTimeout)
		if err != nil {
			if y.ctx.Err() != nil {
				return 0, context.Cause(y.ctx)
			}
			if err := timeout(); err != nil {
				return 0, err
			}
			continue
		}
		if b == yCAN {
			if cans++; cans >= 2 {
				return 0, ErrRefused
			}
			continue
		}
		cans = 0
		if bytes.IndexByte(want, b) >= 0 {
			return b, nil
		}
	}
}

// block sends a block until it is acknowledged, at most tries times more.
func (y *ySender) block(p []byte, tries int) error {
	for try := 0; try <= tries; try++ {
		// An answer that arrived late belongs to an earlier block; a
		// cancellation still counts.
		for cans := 0; ; {
			b, err := y.l.Next(y.ctx, 0)
			if err != nil {
				break
			}
			if b != yCAN {
				cans = 0
			} else if cans++; cans >= 2 {
				return ErrRefused
			}
		}
		if _, err := y.l.Write(p); err != nil {
			return err
		}
		timedOut := errors.New("no answer")
		b, err := y.wait(func() error { return timedOut }, yACK, yNAK)
		switch {
		case err == nil && b == yACK:
			return nil
		case err == nil, errors.Is(err, timedOut):
			continue
		default:
			return err
		}
	}
	return ErrTooManyRetries
}

// ready waits for the receiver's 'C'.
func (y *ySender) ready(limit int) error {
	waited := 0
	_, err := y.wait(func() error {
		if waited++; waited >= limit {
			return ErrNoReceiver
		}
		return nil
	}, yCRC)
	return err
}

func sendYmodem(ctx context.Context, l Link, name string, data []byte, progress Progress) error {
	y := &ySender{ctx: ctx, l: l}
	if err := y.ready(max(1, int(StartTimeout/replyTimeout))); err != nil {
		return err
	}
	// A stray 'C' in the console output looks like a receiver. If nobody
	// takes the header, there is none.
	if err := y.block(yHeader(name, len(data)), max(1, int(StartTimeout/replyTimeout))); err != nil {
		if errors.Is(err, ErrTooManyRetries) {
			return ErrNoReceiver
		}
		return err
	}
	if err := y.ready(maxRetries); err != nil {
		return err
	}
	total := int64(len(data))
	progress(0, total)
	for off, seq := 0, 1; off < len(data); off, seq = off+1024, seq+1 {
		end := min(off+1024, len(data))
		if err := y.block(yBlock(seq, data[off:end], 1024), maxRetries); err != nil {
			return err
		}
		progress(int64(end), total)
	}
	// The end of the file. Receivers may answer the first EOT with NAK.
	done := false
	for try := 0; try <= maxRetries && !done; try++ {
		if _, err := l.Write([]byte{yEOT}); err != nil {
			return err
		}
		timedOut := errors.New("no answer")
		b, err := y.wait(func() error { return timedOut }, yACK, yNAK)
		if err != nil && !errors.Is(err, timedOut) {
			return err
		}
		done = err == nil && b == yACK
	}
	if !done {
		return ErrTooManyRetries
	}
	// The receiver now asks for the next file; an empty header says there
	// is none. Receivers that stop after one file ask for nothing.
	if err := y.ready(1); err != nil {
		if errors.Is(err, ErrNoReceiver) {
			return nil
		}
		return err
	}
	err := y.block(yHeader("", 0), 2)
	if errors.Is(err, ErrTooManyRetries) {
		return nil
	}
	return err
}

// ReceiveYmodem receives one file the way U-Boot's loady does.
func ReceiveYmodem(ctx context.Context, l Link) (name string, data []byte, err error) {
	put := func(b ...byte) error { _, err := l.Write(b); return err }
	// readBlock returns the block's number and data, or eot.
	readBlock := func() (seq int, d []byte, eot bool, err error) {
		lead, err := l.Next(ctx, byteTimeout)
		if err != nil {
			return 0, nil, false, err
		}
		size := 0
		switch lead {
		case ySOH:
			size = 128
		case ySTX:
			size = 1024
		case yEOT:
			return 0, nil, true, nil
		case yCAN:
			return 0, nil, false, ErrRefused
		default:
			return 0, nil, false, errBadPacket
		}
		buf := make([]byte, size+4)
		for i := range buf {
			if buf[i], err = l.Next(ctx, byteTimeout); err != nil {
				return 0, nil, false, err
			}
		}
		if buf[0] != ^buf[1] || crc16(buf[2:size+2]) != uint16(buf[size+2])<<8|uint16(buf[size+3]) {
			return 0, nil, false, errBadPacket
		}
		return int(buf[0]), buf[2 : size+2], false, nil
	}
	// next answers with ask and waits for a good block. After a damaged
	// or incomplete one it asks again with again: 'C' before the first
	// block of a file, NAK later.
	next := func(ask, again byte) (int, []byte, bool, error) {
		for try := 0; ; try++ {
			if err := put(ask); err != nil {
				return 0, nil, false, err
			}
			seq, d, eot, err := readBlock()
			if err == nil || errors.Is(err, ErrRefused) || ctx.Err() != nil {
				return seq, d, eot, err
			}
			if try >= maxRetries*4 {
				return 0, nil, false, ErrTimeout
			}
			ask = again
		}
	}
	_, head, _, err := next(yCRC, yCRC)
	if err != nil {
		return "", nil, err
	}
	name, rest, _ := strings.Cut(string(head), "\x00")
	size := -1
	if f := strings.Fields(strings.TrimRight(rest, "\x00")); len(f) > 0 {
		if n, err := strconv.Atoi(f[0]); err == nil {
			size = n
		}
	}
	if err := put(yACK); err != nil {
		return "", nil, err
	}
	want, ask := 1, byte(yCRC)
	for {
		seq, d, eot, err := next(ask, yNAK)
		if err != nil {
			return "", nil, err
		}
		ask = yACK
		if eot {
			break
		}
		switch seq {
		case want & 0xff:
			data = append(data, d...)
			want++
		case (want - 1) & 0xff:
			// Our ACK was lost and the block came again.
		default:
			_ = put(yCAN, yCAN)
			return "", nil, fmt.Errorf("block %d arrived, block %d was due", seq, want&0xff)
		}
	}
	if size >= 0 && size <= len(data) {
		data = data[:size]
	}
	// Acknowledge the end and take the empty header that closes the batch.
	if err := put(yACK); err != nil {
		return "", nil, err
	}
	if _, _, _, err := next(yCRC, yCRC); err == nil {
		_ = put(yACK)
	}
	return name, data, nil
}
