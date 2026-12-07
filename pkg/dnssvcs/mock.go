package dnssvcs

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
)

// MockClient is an in-memory zone for tests. Calls records each write.
type MockClient struct {
	mu      sync.Mutex
	Zone    string // suffix added to names, such as "z.internal"
	Records map[string]Record
	Calls   []string
	Listed  int // number of ListRecords calls
	// Err, when set, is returned by every call.
	Err  error
	next int
}

func (m *MockClient) ListRecords(_ context.Context, _, _, recordType string) ([]Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Listed++
	if m.Err != nil {
		return nil, m.Err
	}
	var out []Record
	for _, r := range m.Records {
		if r.Type == recordType {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *MockClient) CreateRecord(_ context.Context, _, _ string, r Record) (*Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return nil, m.Err
	}
	m.Calls = append(m.Calls, fmt.Sprintf("create %s %s %s", r.Type, r.Name, r.Content))
	if m.Records == nil {
		m.Records = map[string]Record{}
	}
	m.next++
	r.ID = r.Type + ":" + strconv.Itoa(m.next)
	if !strings.HasSuffix(r.Name, "."+m.Zone) {
		r.Name += "." + m.Zone
	}
	m.Records[r.ID] = r
	return &r, nil
}

func (m *MockClient) UpdateRecord(_ context.Context, _, _ string, r Record) (*Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return nil, m.Err
	}
	m.Calls = append(m.Calls, fmt.Sprintf("update %s %s", r.ID, r.Content))
	old := m.Records[r.ID]
	old.Content, old.TTL = r.Content, r.TTL
	m.Records[r.ID] = old
	return &old, nil
}

func (m *MockClient) DeleteRecord(_ context.Context, _, _, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return m.Err
	}
	m.Calls = append(m.Calls, "delete "+id)
	delete(m.Records, id)
	return nil
}
