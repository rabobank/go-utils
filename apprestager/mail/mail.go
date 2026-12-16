package mail

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"
)

type Message struct {
	To      string `json:"to"`
	Cc      string `json:"cc"`
	Subject string `json:"subject"`
	Message string `json:"message"`
}

type spaceKey struct {
	org, space string
}

type Notifications struct {
	contacts map[spaceKey]string
	cfEnv    string
	mu       sync.Mutex
	messages []Message
}

func New(spaceConfigLocation string) (*Notifications, error) {
	return NewWithEnvironment(spaceConfigLocation, "")
}

func NewWithEnvironment(spaceConfigLocation, cfEnv string) (*Notifications, error) {
	info, err := os.Stat(spaceConfigLocation)
	if err != nil {
		return nil, fmt.Errorf("access space config location: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("space config location %q is not a directory", spaceConfigLocation)
	}
	n := &Notifications{contacts: make(map[spaceKey]string), cfEnv: strings.TrimSpace(cfEnv)}
	err = filepath.WalkDir(spaceConfigLocation, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || entry.Name() != "spaceConfig.yml" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		var config struct {
			Org      string `yaml:"org"`
			Space    string `yaml:"space"`
			Metadata struct {
				Contact string `yaml:"contact"`
			} `yaml:"metadata"`
		}
		if err := yaml.Unmarshal(data, &config); err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		key := spaceKey{strings.TrimSpace(config.Org), strings.TrimSpace(config.Space)}
		if key.org == "" || key.space == "" {
			return fmt.Errorf("%s is missing org or space", path)
		}
		if _, exists := n.contacts[key]; exists {
			return fmt.Errorf("duplicate space config for %s/%s in %s", key.org, key.space, path)
		}
		n.contacts[key] = strings.TrimSpace(config.Metadata.Contact)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("load space configs: %w", err)
	}
	if len(n.contacts) == 0 {
		return nil, fmt.Errorf("no spaceConfig.yml files found in %q", spaceConfigLocation)
	}
	return n, nil
}

func (n *Notifications) AddFailure(org, space, app string, failure error) error {
	if failure == nil {
		return fmt.Errorf("cannot create failure email without an error")
	}
	contact := n.contacts[spaceKey{org, space}]
	if contact == "" {
		return fmt.Errorf("no metadata.contact configured for %s/%s", org, space)
	}
	message := Message{
		To:      contact,
		Subject: fmt.Sprintf("App restage/restart failed: %s/%s/%s", org, space, app),
		Message: fmt.Sprintf("Restaging or restarting app %s in org %s, space %s failed.\n\nError: %s\n", app, org, space, failure),
	}
	if n.cfEnv != "" {
		message.Subject = fmt.Sprintf("[%s] %s", n.cfEnv, message.Subject)
		message.Message = fmt.Sprintf("CF environment: %s\n\n%s", n.cfEnv, message.Message)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.messages = append(n.messages, message)
	return nil
}

func (n *Notifications) Write(w io.Writer) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.messages) == 0 {
		return nil
	}
	sort.Slice(n.messages, func(i, j int) bool {
		return n.messages[i].Subject < n.messages[j].Subject
	})
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(n.messages); err != nil {
		return fmt.Errorf("write failure emails: %w", err)
	}
	return nil
}
