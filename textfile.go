package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"unicode/utf16"
	"unicode/utf8"
)

var errNotRegular = errors.New("this is not a regular file, but a pipe or a device")

// openRegular opens only ordinary files. Opening a pipe can wait forever, and reading a device has no end.
func openRegular(path string) (*os.File, os.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if info.IsDir() {
		return nil, nil, errors.New("this is a folder, not a file")
	}
	// some files in cloud folders on Windows are irregular
	if info.Mode()&os.ModeType&^os.ModeIrregular != 0 {
		return nil, nil, errNotRegular
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	if info, err = file.Stat(); err != nil {
		file.Close()
		return nil, nil, err
	}
	return file, info, nil
}

// textReader gives the text of a file as UTF-8. UTF-16 counts as text only with a byte order mark.
func textReader(from io.Reader) (r *bufio.Reader, binaryFile bool, err error) {
	const size = 16 << 10
	r = bufio.NewReaderSize(from, size)
	if mark, _ := r.Peek(2); isUTF16(mark) {
		order := byteOrder(mark)
		r.Discard(2)
		r = bufio.NewReaderSize(&utf16Reader{from: r, order: order}, size)
	}
	head, err := r.Peek(8000)
	if err != nil && err != io.EOF {
		return nil, false, err
	}
	return r, bytes.IndexByte(head, 0) >= 0, nil
}

func isUTF16(data []byte) bool {
	return bytes.HasPrefix(data, []byte{0xFF, 0xFE}) || bytes.HasPrefix(data, []byte{0xFE, 0xFF})
}

func byteOrder(mark []byte) utf16Order {
	if mark[0] == 0xFE {
		return binary.BigEndian
	}
	return binary.LittleEndian
}

// both byte orders have both, but no interface does
type utf16Order interface {
	binary.ByteOrder
	binary.AppendByteOrder
}

type utf16Reader struct {
	from  *bufio.Reader
	order utf16Order
	out   []byte
}

func (u *utf16Reader) Read(p []byte) (int, error) {
	if len(u.out) == 0 {
		u.out = u.out[:0]
		for len(u.out) < 4096 {
			r, err := u.next()
			if err == io.EOF && len(u.out) > 0 {
				break
			}
			if err != nil {
				return 0, err
			}
			u.out = utf8.AppendRune(u.out, r)
		}
	}
	n := copy(p, u.out)
	u.out = u.out[n:]
	return n, nil
}

// next gives U+FFFD for half a character.
func (u *utf16Reader) next() (rune, error) {
	var unit [2]byte
	if _, err := io.ReadFull(u.from, unit[:]); err == io.ErrUnexpectedEOF {
		return utf8.RuneError, nil
	} else if err != nil {
		return 0, err
	}
	r := rune(u.order.Uint16(unit[:]))
	if !utf16.IsSurrogate(r) {
		return r, nil
	}
	if second, err := u.from.Peek(2); err == nil {
		if full := utf16.DecodeRune(r, rune(u.order.Uint16(second))); full != utf8.RuneError {
			u.from.Discard(2)
			return full, nil
		}
	}
	return utf8.RuneError, nil
}

// changeText changes the text of a file and keeps its encoding.
func changeText(data []byte, change func(string) (string, error)) (string, error) {
	if !isUTF16(data) {
		return change(string(data))
	}
	r, binaryFile, err := textReader(bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	text, err := io.ReadAll(r)
	if err != nil {
		return "", err
	}
	if order := byteOrder(data); binaryFile || !bytes.Equal(encodeUTF16(order, string(text)), data) {
		return "", errors.New("this file starts like UTF-16 text, but parts of it are not valid UTF-16, and saving it would damage them. Nothing was changed. Use run_command to change it")
	} else if changed, err := change(string(text)); err != nil {
		return "", err
	} else {
		return string(encodeUTF16(order, changed)), nil
	}
}

func encodeUTF16(order utf16Order, text string) []byte {
	data := order.AppendUint16(make([]byte, 0, 2+2*len(text)), 0xFEFF)
	for _, r := range text {
		if a, b := utf16.EncodeRune(r); a != utf8.RuneError {
			data = order.AppendUint16(order.AppendUint16(data, uint16(a)), uint16(b))
		} else {
			data = order.AppendUint16(data, uint16(r))
		}
	}
	return data
}

// readLine gives the next line without its end, and only its first limit bytes.
// It returns io.EOF only when there is no line left.
func readLine(r *bufio.Reader, limit int) (line string, cut bool, err error) {
	var buf []byte
	for {
		part, err := r.ReadSlice('\n')
		if err != nil && err != bufio.ErrBufferFull && err != io.EOF {
			return "", false, err
		}
		if err == io.EOF && len(part) == 0 && len(buf) == 0 {
			return "", false, io.EOF
		}
		room := limit - len(buf)
		if whole := bytes.TrimSuffix(part, []byte("\n")); len(whole) > room {
			cut = true
			buf = append(buf, whole[:room]...)
		} else {
			buf = append(buf, whole...)
		}
		if err != bufio.ErrBufferFull {
			return string(bytes.TrimSuffix(buf, []byte("\r"))), cut, nil
		}
	}
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
