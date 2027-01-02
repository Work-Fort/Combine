package domain

import (
	"bufio"
	"bytes"
	"errors"
	"io"
)

// MaxBlobLineBytes bounds the content of one line of BlobLines.
const MaxBlobLineBytes = 64 << 10

// ReadBlobLines returns the lines start to end (from 1, inclusive) of a file, and how many
// it has. A binary file has no lines, and only its start is read.
func ReadBlobLines(rd io.Reader, start, end int) (*BlobLines, error) {
	br := bufio.NewReaderSize(rd, 64<<10)
	res := &BlobLines{Lines: []BlobLine{}}
	head, err := br.Peek(BinarySniffBytes)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return nil, err
	}
	if bytes.IndexByte(head, 0) >= 0 {
		res.IsBinary = true
		return res, nil
	}
	for {
		n := res.TotalLines + 1
		var buf []byte
		size := 0
		var err error
		for {
			var chunk []byte
			chunk, err = br.ReadSlice('\n')
			size += len(chunk)
			if n >= start && n <= end {
				if room := MaxBlobLineBytes + 1 - len(buf); room > 0 {
					buf = append(buf, chunk[:min(len(chunk), room)]...)
				}
			}
			if !errors.Is(err, bufio.ErrBufferFull) {
				break
			}
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if size == 0 {
			return res, nil
		}
		res.TotalLines = n
		if n >= start && n <= end {
			buf = bytes.TrimSuffix(buf, []byte("\n"))
			line := BlobLine{Line: n}
			if len(buf) > MaxBlobLineBytes {
				buf, line.Truncated = buf[:MaxBlobLineBytes], true
			}
			line.Content = string(buf)
			res.Lines = append(res.Lines, line)
		}
		if err != nil {
			return res, nil
		}
	}
}
