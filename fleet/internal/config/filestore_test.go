package config

import (
	"strings"
	"testing"
)

func TestTheFileStore(t *testing.T) {
	good := func() FileStore { return FileStore{Bucket: "made-up-bucket", Region: "ap-south-1", Prefix: "/files/"} }
	s := good()
	s.defaults("/home/op")
	if err := s.validate(); err != nil || s.Prefix != "files" || s.MaxBytes != 50<<20 || s.MaxPerMessage != 10 || s.MaxSessionBytes != 1<<30 || len(s.Types) != 1 {
		t.Errorf("%+v %v", s, err)
	}
	for want, change := range map[string]func(*FileStore){
		"bucket":            func(s *FileStore) { s.Bucket = "A/b" },
		"region":            func(s *FileStore) { s.Region = "" },
		"prefix":            func(s *FileStore) { s.Prefix = "a/../b" },
		"max_bytes":         func(s *FileStore) { s.MaxBytes = 6 << 30 },
		"max_session_bytes": func(s *FileStore) { s.MaxSessionBytes = 1 << 20 },
		"max_per_message":   func(s *FileStore) { s.MaxPerMessage = -1 },
		"types":             func(s *FileStore) { s.Types = []string{"png"} },
		"endpoint":          func(s *FileStore) { s.Endpoint = "ftp://x" },
		"not both":          func(s *FileStore) { s.Credentials = FileStoreAccount{Command: []string{"x"}, Profile: "y"} },
	} {
		s := good()
		change(&s)
		s.defaults("/home/op")
		if err := s.validate(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
}
