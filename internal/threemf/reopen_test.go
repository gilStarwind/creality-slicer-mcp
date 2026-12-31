package threemf

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestSaveSaysWhenOnlyTheReopenFailed(t *testing.T) {
	old := rebindFile
	t.Cleanup(func() { rebindFile = old })
	rebindFile = func(*Project, string) error { return errors.New("held") }
	file := filepath.Join(t.TempDir(), "p.3mf")
	p := New(NewOptions{AppVersion: "7.3.0.1"})
	defer p.Close()
	if err := p.Save(file); !errors.Is(err, ErrReopen) || errors.Is(err, ErrReplace) {
		t.Fatalf("error %v", err)
	}
	q, err := Open(file)
	if err != nil {
		t.Fatalf("the file was not written: %v", err)
	}
	q.Close()
}
