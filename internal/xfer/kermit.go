package xfer

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Kermit, as far as U-Boot's loadb goes: stop-and-wait, block check 1,
// control-character quoting with '#', no 8th-bit or repeat prefixes (the
// line is 8-bit clean), and long packets when the receiver offers them.
const (
	kMark  = 0x01
	kEOL   = 0x0D
	kQuote = '#'
	// kShortData is the most data a normal packet holds: its length
	// field counts sequence, type, data and check and ends at 94.
	kShortData = 91
	// kLongData is the most data we put in a long packet. Larger packets
	// gain little at serial speeds and cost more per retry.
	kLongData = 1000
)

func tochar(x int) byte { return byte(x + 32) }
func unchar(c byte) int { return int(c) - 32 }

// kCheck is block check 1 over the packet from its length field on.
func kCheck(p []byte) byte {
	s := 0
	for _, b := range p {
		s += int(b)
	}
	return tochar((s + (s>>6)&3) & 0x3f)
}

// kPacket builds a packet. Data longer than a normal packet holds makes a
// long packet, which the receiver must have offered.
func kPacket(seq int, typ byte, data []byte) []byte {
	p := []byte{kMark}
	if len(data) <= kShortData {
		p = append(p, tochar(len(data)+3), tochar(seq), typ)
	} else {
		n := len(data) + 1
		p = append(p, tochar(0), tochar(seq), typ, tochar(n/95), tochar(n%95))
		p = append(p, kCheck(p[1:]))
	}
	p = append(p, data...)
	p = append(p, kCheck(p[1:]), kEOL)
	return p
}

// kEncode appends one file byte, quoted if it is a control character or
// the quote itself.
func kEncode(dst []byte, b byte) []byte {
	switch c := b & 0x7f; {
	case c < 0x20 || c == 0x7f:
		return append(dst, kQuote, b^0x40)
	case c == kQuote:
		return append(dst, kQuote, b)
	}
	return append(dst, b)
}

// kDecode undoes kEncode for the byte after a quote, as U-Boot does.
func kDecode(b byte) byte {
	switch {
	case b&0x60 == 0x40:
		return b &^ 0x40
	case b&0x7f == 0x3f:
		return b | 0x40
	}
	return b
}

var errBadPacket = errors.New("damaged packet")

// kRead reads one packet, waiting up to wait for each byte. strict refuses
// control characters inside a packet, as U-Boot does.
func kRead(ctx context.Context, l Link, wait time.Duration, strict bool) (seq int, typ byte, data []byte, err error) {
	for {
		b, err := l.Next(ctx, wait)
		if err != nil {
			return 0, 0, nil, err
		}
		if b == kMark {
			break
		}
		if strict && b == 0x03 {
			// Ctrl-C between packets ends U-Boot's download.
			return 0, 0, nil, ErrRefused
		}
	}
	var sum []byte
	next := func() (byte, error) {
		b, err := l.Next(ctx, wait)
		if err != nil {
			return 0, err
		}
		if strict && b&0xE0 == 0 {
			return 0, errBadPacket
		}
		sum = append(sum, b)
		return b, nil
	}
	head := make([]byte, 3)
	for i := range head {
		if head[i], err = next(); err != nil {
			return 0, 0, nil, err
		}
	}
	n := unchar(head[0]) - 3
	if unchar(head[0]) == 0 {
		var ext [3]byte
		for i := range ext {
			if ext[i], err = next(); err != nil {
				return 0, 0, nil, err
			}
		}
		if ext[2] != kCheck(sum[:5]) {
			return 0, 0, nil, errBadPacket
		}
		n = unchar(ext[0])*95 + unchar(ext[1]) - 1
	}
	if n < 0 || n > 9024 {
		return 0, 0, nil, errBadPacket
	}
	data = make([]byte, n)
	for i := range data {
		if data[i], err = next(); err != nil {
			return 0, 0, nil, err
		}
	}
	want := kCheck(sum)
	check, err := l.Next(ctx, wait)
	if err != nil {
		return 0, 0, nil, err
	}
	if check != want {
		return 0, 0, nil, errBadPacket
	}
	return unchar(head[1]) & 63, head[2], data, nil
}

type kSender struct {
	ctx context.Context
	l   Link
	seq int
}

// exchange sends a packet until the receiver acknowledges it and returns
// the data of the acknowledgement.
func (k *kSender) exchange(typ byte, data []byte) ([]byte, error) {
	p := kPacket(k.seq, typ, data)
	tries := maxRetries
	if typ == 'S' {
		// The first packet waits for the receiver as long as YMODEM does.
		tries = max(1, int(StartTimeout/replyTimeout))
	}
	for try := 0; try <= tries; try++ {
		if _, err := k.l.Write(p); err != nil {
			return nil, err
		}
		seq, rtyp, reply, err := kRead(k.ctx, k.l, replyTimeout, false)
		switch {
		case err != nil && k.ctx.Err() != nil:
			return nil, context.Cause(k.ctx)
		case err != nil:
			continue
		case rtyp == 'E':
			return nil, fmt.Errorf("%w: %s", ErrRefused, reply)
		case rtyp == 'Y' && seq == k.seq, rtyp == 'N' && seq == (k.seq+1)&63:
			// A NAK for the next packet says this one arrived.
			k.seq = (k.seq + 1) & 63
			return reply, nil
		}
	}
	if typ == 'S' {
		return nil, ErrNoReceiver
	}
	return nil, ErrTooManyRetries
}

func sendKermit(ctx context.Context, l Link, name string, data []byte, progress Progress) error {
	k := &kSender{ctx: ctx, l: l}
	// Our parameters: packets up to 94, 5 s timeout, no padding, CR ends a
	// packet, '#' quotes, no 8th-bit quoting, block check 1, no repeat
	// prefix, long packets up to kLongData.
	params := []byte{tochar(94), tochar(5), tochar(0), 0 ^ 0x40, tochar(kEOL), kQuote, 'N', '1', ' ',
		tochar(2), tochar(0), tochar(kLongData / 95), tochar(kLongData % 95)}
	reply, err := k.exchange('S', params)
	if err != nil {
		return err
	}
	room := kShortData
	if len(reply) > 0 && unchar(reply[0]) >= 10 && unchar(reply[0])-3 < room {
		room = unchar(reply[0]) - 3
	}
	if len(reply) > 12 && unchar(reply[9])&2 != 0 {
		if n := unchar(reply[11])*95 + unchar(reply[12]) - 1; n > room {
			room = min(n, kLongData)
		}
	}
	if _, err := k.exchange('F', []byte(name)); err != nil {
		return err
	}
	total := int64(len(data))
	progress(0, total)
	for sent := 0; sent < len(data); {
		var chunk []byte
		n := 0
		for sent+n < len(data) && len(chunk)+2 <= room {
			chunk = kEncode(chunk, data[sent+n])
			n++
		}
		if _, err := k.exchange('D', chunk); err != nil {
			return err
		}
		sent += n
		progress(int64(sent), total)
	}
	if _, err := k.exchange('Z', nil); err != nil {
		return err
	}
	_, err = k.exchange('B', nil)
	return err
}

// ReceiveKermit receives one file the way U-Boot's loadb does: it answers
// every packet, takes the data of D packets and stops after the B packet.
// longPackets says whether to offer long packets, which older U-Boot
// versions do not.
func ReceiveKermit(ctx context.Context, l Link, longPackets bool) (name string, data []byte, err error) {
	ack := func(seq int, typ byte, d []byte) error {
		_, err := l.Write(kPacket(seq, typ, d))
		return err
	}
	last := -1
	for {
		seq, typ, d, err := kRead(ctx, l, byteTimeout, true)
		switch {
		case errors.Is(err, errBadPacket):
			if err := ack((last+1)&63, 'N', nil); err != nil {
				return "", nil, err
			}
			continue
		case errors.Is(err, ErrTimeout):
			continue
		case err != nil:
			return "", nil, err
		}
		// The packet's last byte must be the end-of-line character.
		if b, err := l.Next(ctx, byteTimeout); err != nil || b != kEOL {
			if err := ack(seq, 'N', nil); err != nil {
				return "", nil, err
			}
			continue
		}
		again := seq == last
		last = seq
		switch typ {
		case 'S':
			params := []byte{tochar(94), tochar(1), tochar(0), 0 ^ 0x40, tochar(kEOL), kQuote, 'N', '1', ' '}
			if longPackets {
				params = append(params, tochar(2), tochar(0), tochar(kLongData/95), tochar(kLongData%95))
			}
			err = ack(seq, 'Y', params)
		case 'F':
			if !again {
				name = string(d)
			}
			err = ack(seq, 'Y', nil)
		case 'D':
			if !again {
				for i := 0; i < len(d); i++ {
					if d[i] == kQuote && i+1 < len(d) {
						i++
						data = append(data, kDecode(d[i]))
					} else {
						data = append(data, d[i])
					}
				}
			}
			err = ack(seq, 'Y', nil)
		case 'B':
			return name, data, ack(seq, 'Y', nil)
		default:
			err = ack(seq, 'Y', nil)
		}
		if err != nil {
			return "", nil, err
		}
	}
}
