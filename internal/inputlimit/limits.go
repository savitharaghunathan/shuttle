package inputlimit

import (
	"errors"
	"fmt"
	"io"
	"os"
)

const (
	MaxTaskSpecBytes   int64 = 1 << 20
	MaxConfigBytes     int64 = 1 << 20
	MaxPipelineBytes   int64 = 1 << 20
	MaxAPIRequestBytes int64 = 2 << 20
)

var ErrTooLarge = errors.New("input exceeds size limit")

func Check(data []byte, max int64) error {
	if int64(len(data)) > max {
		return fmt.Errorf("input is %d bytes; limit is %d bytes: %w", len(data), max, ErrTooLarge)
	}
	return nil
}

func ReadFile(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s: %w", path, ErrTooLarge)
	}
	return data, nil
}
