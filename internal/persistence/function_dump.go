package persistence

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
)

// Redis' FUNCTION DUMP payload holds each library's code as an RDB string
// after the RDB_OPCODE_FUNCTION2 opcode, followed by the RDB version and the
// checksum, as a key's DUMP payload is.
const (
	rdbOpcodeFunction2 = 245
	// rdbOpcodeHashTemplate (Redis 8.10) records a HIMPORT field set.
	rdbOpcodeHashTemplate  = 242
	rdbOpcodeFunctionPreGA = 246
)

// EncodeFunctionDump returns the FUNCTION DUMP payload of the libraries
// whose code is codes.
func EncodeFunctionDump(codes []string) []byte {
	var out []byte
	for _, code := range codes {
		out = append(out, rdbOpcodeFunction2)
		out = appendDumpLength(out, uint64(len(code)))
		out = append(out, code...)
	}
	out = binary.LittleEndian.AppendUint16(out, 11)
	return binary.LittleEndian.AppendUint64(out, rdbChecksum(0, out))
}

// DecodeFunctionDump returns the library codes of a FUNCTION DUMP payload,
// failing with Redis' FUNCTION RESTORE errors.
func DecodeFunctionDump(payload []byte) ([]string, error) {
	if len(payload) < 10 {
		return nil, ErrDumpChecksum
	}
	version := binary.LittleEndian.Uint16(payload[len(payload)-10:])
	if version > maxRDBVersion || binary.LittleEndian.Uint64(payload[len(payload)-8:]) != rdbChecksum(0, payload[:len(payload)-8]) {
		return nil, ErrDumpChecksum
	}
	d := &dumpDecoder{data: payload[:len(payload)-10]}
	var codes []string
	for d.pos < len(d.data) {
		switch d.byte() {
		case rdbOpcodeFunction2:
		case rdbOpcodeFunctionPreGA:
			return nil, errors.New("ERR Pre-GA function format not supported")
		default:
			return nil, errors.New("ERR given type is not a function")
		}
		code := d.str()
		if d.err != nil {
			return nil, errors.New("ERR failed loading the given functions payload")
		}
		codes = append(codes, code)
	}
	return codes, nil
}

// FunctionsAux is the aux field of a snapshot that holds all libraries when
// some are created ones, for which the RDB format has no place. The reader
// leaves the libraries of any RDB there.
const FunctionsAux = "cachestorm-functions"

// FunctionLibrary is a function library as a dump holds it. Created marks one
// made by FUNCTION CREATE, which Redis does not have: its code has no header
// naming it.
type FunctionLibrary struct {
	Name, Code string
	Created    bool
}

// libraryDumpMagic starts a payload in CacheStorm's own form: each library's
// name, a byte that is 1 for a loaded one, and its code.
const libraryDumpMagic = "CSFN\x01"

// EncodeLibraries returns the FUNCTION DUMP payload of libs, in Redis' form
// unless one of them was created.
func EncodeLibraries(libs []FunctionLibrary) []byte {
	if !slices.ContainsFunc(libs, func(l FunctionLibrary) bool { return l.Created }) {
		codes := make([]string, len(libs))
		for i, l := range libs {
			codes[i] = l.Code
		}
		return EncodeFunctionDump(codes)
	}
	out := []byte(libraryDumpMagic)
	text := func(s string) {
		out = append(binary.AppendUvarint(out, uint64(len(s))), s...)
	}
	for _, l := range libs {
		text(l.Name)
		if l.Created {
			out = append(out, 0)
		} else {
			out = append(out, 1)
		}
		text(l.Code)
	}
	return out
}

// DecodeLibraries returns the libraries of a payload in either form. The
// name of a loaded one may be empty, as its code gives it.
func DecodeLibraries(payload []byte) ([]FunctionLibrary, error) {
	rest, own := bytes.CutPrefix(payload, []byte(libraryDumpMagic))
	if !own {
		codes, err := DecodeFunctionDump(payload)
		if err != nil {
			return nil, err
		}
		libs := make([]FunctionLibrary, len(codes))
		for i, code := range codes {
			libs[i].Code = code
		}
		return libs, nil
	}
	text := func() (string, bool) {
		n, w := binary.Uvarint(rest)
		if w <= 0 || uint64(len(rest)-w) < n {
			return "", false
		}
		s := string(rest[w : w+int(n)])
		rest = rest[w+int(n):]
		return s, true
	}
	var libs []FunctionLibrary
	for len(rest) > 0 {
		name, ok := text()
		if !ok || len(rest) == 0 {
			return nil, ErrDumpChecksum
		}
		l := FunctionLibrary{Name: name, Created: rest[0] != 1}
		rest = rest[1:]
		if l.Code, ok = text(); !ok {
			return nil, ErrDumpChecksum
		}
		libs = append(libs, l)
	}
	return libs, nil
}

// SplitLibraries returns the code of a payload's loaded libraries, which
// Redis can load, and whether there are created ones besides.
func SplitLibraries(payload []byte) (codes []string, created bool, err error) {
	libs, err := DecodeLibraries(payload)
	for _, l := range libs {
		if l.Created {
			created = true
		} else {
			codes = append(codes, l.Code)
		}
	}
	return codes, created, err
}
