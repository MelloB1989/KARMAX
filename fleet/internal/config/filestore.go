package config

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// FileStore is where the files that people attach to what they write to a
// session are kept: a bucket of S3 (internal/attach). See docs/FLEET-FILES.md.
type FileStore struct {
	Bucket string `yaml:"bucket"`
	Region string `yaml:"region"`
	// Prefix is before every key, "" for none.
	Prefix string `yaml:"prefix"`
	// Endpoint is another server that speaks as S3 does; for tests.
	Endpoint    string           `yaml:"endpoint"`
	Credentials FileStoreAccount `yaml:"credentials"`
	// MaxBytes is the largest file; default 50 MB.
	MaxBytes int64 `yaml:"max_bytes"`
	// MaxSessionBytes is how much lies in one session's folder, or one chat's, at most; default 1 GB.
	MaxSessionBytes int64 `yaml:"max_session_bytes"`
	// MaxPerMessage is how many go with one message; default 10.
	MaxPerMessage int `yaml:"max_per_message"`
	// Types are the media types that are taken: image/png, image/*; default all.
	Types []string `yaml:"types"`
}

// FileStoreAccount is how fleetd logs in to the store: a command that prints
// the JSON of AWS's credential_process, or a profile of the AWS CLI; with
// neither, the environment's keys, else what the AWS CLI finds by itself.
type FileStoreAccount struct {
	Command []string `yaml:"command"`
	Profile string   `yaml:"profile"`
}

var (
	bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	keyPrefix  = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9_-][A-Za-z0-9._-]*)*$`)
	mediaType  = regexp.MustCompile(`^(\*/\*|[a-z0-9.+-]+/(\*|[a-z0-9.+-]+))$`)
)

func (s *FileStore) defaults(home string) {
	s.Prefix = strings.Trim(s.Prefix, "/")
	if s.MaxBytes == 0 {
		s.MaxBytes = 50 << 20
	}
	if s.MaxSessionBytes == 0 {
		s.MaxSessionBytes = max(1<<30, s.MaxBytes)
	}
	if s.MaxPerMessage == 0 {
		s.MaxPerMessage = 10
	}
	if len(s.Types) == 0 {
		s.Types = []string{"*/*"}
	}
	if len(s.Credentials.Command) > 0 {
		s.Credentials.Command[0] = expand(s.Credentials.Command[0], home)
	}
}

func (s *FileStore) validate() error {
	switch {
	case !bucketName.MatchString(s.Bucket):
		return fmt.Errorf("files.store: bucket %q is no bucket's name", s.Bucket)
	case !awsRegion.MatchString(s.Region):
		return fmt.Errorf("files.store: region %q is not a region (want e.g. ap-south-1)", s.Region)
	case s.Prefix != "" && !keyPrefix.MatchString(s.Prefix):
		return fmt.Errorf("files.store: prefix %q: want letters, digits, . _ - and / between", s.Prefix)
	case s.MaxBytes < 0 || s.MaxBytes > 5<<30:
		return fmt.Errorf("files.store: max_bytes %d: want at most 5 GiB, the most of one upload", s.MaxBytes)
	case s.MaxSessionBytes < s.MaxBytes:
		return fmt.Errorf("files.store: max_session_bytes %d: want no less than max_bytes, %d", s.MaxSessionBytes, s.MaxBytes)
	case s.MaxPerMessage < 0 || s.MaxPerMessage > 50:
		return fmt.Errorf("files.store: max_per_message %d: want 1 to 50", s.MaxPerMessage)
	case len(s.Credentials.Command) > 0 && s.Credentials.Profile != "":
		return fmt.Errorf("files.store: credentials: command or profile, not both")
	case len(s.Credentials.Command) > 0 && s.Credentials.Command[0] == "":
		return fmt.Errorf("files.store: credentials: command names no program")
	}
	if s.Endpoint != "" {
		u, err := url.Parse(s.Endpoint)
		if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.User != nil {
			return fmt.Errorf("files.store: endpoint: want http://host:port")
		}
	}
	for _, t := range s.Types {
		if !mediaType.MatchString(t) {
			return fmt.Errorf("files.store: types: %q: want a media type, as image/png or image/*", t)
		}
	}
	return nil
}
