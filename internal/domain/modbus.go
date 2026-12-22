package domain

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"time"
)

// Encodings of a value in holding registers.
const (
	Uint16  = "uint16"
	Int16   = "int16"
	Uint32  = "uint32"
	Int32   = "int32"
	Float32 = "float32"
)

const (
	modbusDial  = 3 * time.Second
	modbusTotal = 25 * time.Second
)

// plc is a small Modbus TCP client. It knows function 3 (read holding
// registers) and function 16 (write multiple registers).
type plc struct {
	conn net.Conn
	unit byte
	next uint16
}

func dialPLC(address string, unit byte) (*plc, error) {
	conn, err := net.DialTimeout("tcp", address, modbusDial)
	if err != nil {
		return nil, err
	}
	if err := conn.SetDeadline(time.Now().Add(modbusTotal)); err != nil {
		conn.Close()
		return nil, err
	}
	return &plc{conn: conn, unit: unit}, nil
}

func (p *plc) call(function byte, body []byte) ([]byte, error) {
	p.next++
	frame := binary.BigEndian.AppendUint16(nil, p.next)
	frame = binary.BigEndian.AppendUint16(frame, 0)
	frame = binary.BigEndian.AppendUint16(frame, uint16(len(body)+2))
	frame = append(frame, p.unit, function)
	if _, err := p.conn.Write(append(frame, body...)); err != nil {
		return nil, err
	}
	head := make([]byte, 7)
	if _, err := io.ReadFull(p.conn, head); err != nil {
		return nil, err
	}
	size := int(binary.BigEndian.Uint16(head[4:]))
	if binary.BigEndian.Uint16(head[2:]) != 0 || size < 3 || size > 254 {
		return nil, errors.New("the answer is not Modbus TCP")
	}
	answer := make([]byte, size-1)
	if _, err := io.ReadFull(p.conn, answer); err != nil {
		return nil, err
	}
	if binary.BigEndian.Uint16(head) != p.next {
		return nil, errors.New("the answer belongs to another request")
	}
	if answer[0] == function|0x80 {
		return nil, fmt.Errorf("the controller refused with exception %d (%s)", answer[1], exception(answer[1]))
	}
	if answer[0] != function {
		return nil, errors.New("the answer has the wrong function code")
	}
	return answer[1:], nil
}

func exception(code byte) string {
	switch code {
	case 1:
		return "function not supported"
	case 2:
		return "register does not exist"
	case 3:
		return "value not permitted"
	case 4:
		return "device failure"
	case 6:
		return "device busy"
	}
	return "see the manual of the controller"
}

func (p *plc) read(register, count uint16) ([]uint16, error) {
	body := binary.BigEndian.AppendUint16(nil, register)
	raw, err := p.call(3, binary.BigEndian.AppendUint16(body, count))
	if err != nil {
		return nil, err
	}
	if len(raw) != 1+2*int(count) || int(raw[0]) != 2*int(count) {
		return nil, errors.New("the answer has the wrong length")
	}
	out := make([]uint16, count)
	for i := range out {
		out[i] = binary.BigEndian.Uint16(raw[1+2*i:])
	}
	return out, nil
}

func (p *plc) write(register uint16, words []uint16) error {
	body := binary.BigEndian.AppendUint16(nil, register)
	body = binary.BigEndian.AppendUint16(body, uint16(len(words)))
	body = append(body, byte(2*len(words)))
	for _, w := range words {
		body = binary.BigEndian.AppendUint16(body, w)
	}
	raw, err := p.call(16, body)
	if err != nil {
		return err
	}
	if len(raw) != 4 || binary.BigEndian.Uint16(raw) != register || int(binary.BigEndian.Uint16(raw[2:])) != len(words) {
		return errors.New("the controller confirmed other registers than were sent")
	}
	return nil
}

// words is how many registers an encoding takes.
func words(encoding string) int64 {
	if encoding == Uint16 || encoding == Int16 {
		return 1
	}
	return 2
}

// encode turns value x factor into registers.
func encode(value, factor float64, encoding string, lowFirst bool) ([]uint16, error) {
	raw := value * factor
	var bits uint32
	if encoding == Float32 {
		if math.Abs(raw) > math.MaxFloat32 {
			return nil, errors.New("the value does not fit into float32")
		}
		bits = math.Float32bits(float32(raw))
	} else {
		raw = math.Round(raw)
		low, high := 0.0, 0.0
		switch encoding {
		case Uint16:
			high = math.MaxUint16
		case Int16:
			low, high = math.MinInt16, math.MaxInt16
		case Uint32:
			high = math.MaxUint32
		case Int32:
			low, high = math.MinInt32, math.MaxInt32
		default:
			return nil, fmt.Errorf("unknown encoding %q", encoding)
		}
		if raw < low || raw > high {
			return nil, fmt.Errorf("%s does not fit into %s", trim(raw), encoding)
		}
		bits = uint32(int64(raw))
	}
	if words(encoding) == 1 {
		return []uint16{uint16(bits)}, nil
	}
	out := []uint16{uint16(bits >> 16), uint16(bits)}
	if lowFirst {
		out[0], out[1] = out[1], out[0]
	}
	return out, nil
}

// decode is the inverse of encode.
func decode(in []uint16, factor float64, encoding string, lowFirst bool) (float64, error) {
	if int64(len(in)) != words(encoding) || factor == 0 {
		return 0, errors.New("wrong number of registers")
	}
	var v float64
	if len(in) == 1 {
		if v = float64(in[0]); encoding == Int16 {
			v = float64(int16(in[0]))
		}
		return v / factor, nil
	}
	high, low := in[0], in[1]
	if lowFirst {
		high, low = low, high
	}
	bits := uint32(high)<<16 | uint32(low)
	switch encoding {
	case Uint32:
		v = float64(bits)
	case Int32:
		v = float64(int32(bits))
	default:
		if v = float64(math.Float32frombits(bits)); math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, errors.New("the registers do not hold a number")
		}
	}
	return v / factor, nil
}

// cell is one value with its place in the controller.
type cell struct {
	tag      string
	register uint16
	encoding string
	factor   float64
	value    float64
}

// writeCells writes all values and says whether any of them may have arrived.
// Everything is encoded before the first write, so a value that does not fit
// leaves the machine untouched.
func writeCells(m Machine, cells []cell) (touched bool, err error) {
	encoded := make([][]uint16, len(cells))
	for i, c := range cells {
		if encoded[i], err = encode(c.value, c.factor, c.encoding, m.LowWordFirst); err != nil {
			return false, fmt.Errorf("%s: %w", c.tag, err)
		}
	}
	p, err := dialPLC(m.Address, byte(m.Unit))
	if err != nil {
		return false, err
	}
	defer p.conn.Close()
	if m.HasReady {
		state, err := p.read(uint16(m.ReadyRegister), 1)
		if err != nil {
			return false, fmt.Errorf("ready register %d: %w", m.ReadyRegister, err)
		}
		if state[0] != 1 {
			return false, fmt.Errorf("the machine is not ready: register %d is %d, not 1", m.ReadyRegister, state[0])
		}
	}
	for i, c := range cells {
		if err := p.write(c.register, encoded[i]); err != nil {
			return true, fmt.Errorf("writing %s: %w", c.tag, err)
		}
	}
	return true, nil
}

// readCells reads every value.
func readCells(m Machine, cells []cell) (map[string]string, error) {
	p, err := dialPLC(m.Address, byte(m.Unit))
	if err != nil {
		return nil, err
	}
	defer p.conn.Close()
	out := make(map[string]string, len(cells))
	for _, c := range cells {
		raw, err := p.read(c.register, uint16(words(c.encoding)))
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", c.tag, err)
		}
		v, err := decode(raw, c.factor, c.encoding, m.LowWordFirst)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", c.tag, err)
		}
		out[c.tag] = trim(v)
	}
	return out, nil
}
