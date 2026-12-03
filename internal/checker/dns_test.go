package checker

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"testing"

	"github.com/andrianjunior8/pantau/internal/config"
)

// fakeResolver answers from fixed data and fails with err when set.
type fakeResolver struct {
	ips   []netip.Addr
	cname string
	mx    []*net.MX
	ns    []*net.NS
	txt   []string
	err   error
	// network records the network asked for by LookupNetIP.
	network string
}

func (f *fakeResolver) LookupNetIP(_ context.Context, network, _ string) ([]netip.Addr, error) {
	f.network = network
	return f.ips, f.err
}
func (f *fakeResolver) LookupCNAME(context.Context, string) (string, error) { return f.cname, f.err }
func (f *fakeResolver) LookupMX(context.Context, string) ([]*net.MX, error) { return f.mx, f.err }
func (f *fakeResolver) LookupNS(context.Context, string) ([]*net.NS, error) { return f.ns, f.err }
func (f *fakeResolver) LookupTXT(context.Context, string) ([]string, error) { return f.txt, f.err }

func dnsChecker(recordType string, expected []string, r *fakeResolver) *DNS {
	d := newDNS(config.MonitorConfig{
		Type: config.TypeDNS, Target: "example.com", RecordType: recordType, ExpectedRecords: expected,
	})
	d.Resolver = r
	return d
}

func TestDNS(t *testing.T) {
	ips := []netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")}
	notFound := &net.DNSError{Err: "no such host", Name: "example.com", IsNotFound: true}
	timeout := &net.DNSError{Err: "i/o timeout", Name: "example.com", IsTimeout: true}

	tests := []struct {
		name       string
		recordType string
		expected   []string
		resolver   *fakeResolver
		want       Status
		msg        string
	}{
		{name: "A records", recordType: config.RecordA,
			resolver: &fakeResolver{ips: ips}, want: StatusUp, msg: "2 A records"},
		{name: "expected subset present", recordType: config.RecordA, expected: []string{"192.0.2.2"},
			resolver: &fakeResolver{ips: ips}, want: StatusUp},
		{name: "expected record missing", recordType: config.RecordA, expected: []string{"192.0.2.9"},
			resolver: &fakeResolver{ips: ips}, want: StatusDown, msg: "expected A record missing"},
		{name: "no answers", recordType: config.RecordAAAA,
			resolver: &fakeResolver{}, want: StatusDown, msg: "no AAAA records"},
		{name: "names ignore case and trailing dot", recordType: config.RecordMX, expected: []string{"MAIL.example.com"},
			resolver: &fakeResolver{mx: []*net.MX{{Host: "mail.example.com.", Pref: 10}}}, want: StatusUp, msg: "1 MX record"},
		{name: "CNAME", recordType: config.RecordCNAME, expected: []string{"edge.cdn.example"},
			resolver: &fakeResolver{cname: "edge.cdn.example."}, want: StatusUp},
		{name: "NS", recordType: config.RecordNS, expected: []string{"ns1.example.com"},
			resolver: &fakeResolver{ns: []*net.NS{{Host: "ns1.example.com."}, {Host: "ns2.example.com."}}}, want: StatusUp},
		{name: "TXT is case sensitive", recordType: config.RecordTXT, expected: []string{"V=spf1 -all"},
			resolver: &fakeResolver{txt: []string{"v=spf1 -all"}}, want: StatusDown},
		{name: "not found", recordType: config.RecordA,
			resolver: &fakeResolver{err: notFound}, want: StatusDown, msg: "DNS record not found"},
		{name: "timeout", recordType: config.RecordA,
			resolver: &fakeResolver{err: timeout}, want: StatusDown, msg: "timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := dnsChecker(tt.recordType, tt.expected, tt.resolver).Check(context.Background())
			if res.Status != tt.want {
				t.Fatalf("status = %s, want %s (%s / %s)", res.Status, tt.want, res.Message, res.Detail)
			}
			if tt.msg != "" && res.Message != tt.msg {
				t.Errorf("message = %q, want %q", res.Message, tt.msg)
			}
		})
	}
}

func TestDNSAskForRightAddressFamily(t *testing.T) {
	for recordType, network := range map[string]string{config.RecordA: "ip4", config.RecordAAAA: "ip6"} {
		r := &fakeResolver{ips: []netip.Addr{netip.MustParseAddr("192.0.2.1")}}
		dnsChecker(recordType, nil, r).Check(context.Background())
		if r.network != network {
			t.Errorf("%s asked for %q, want %q", recordType, r.network, network)
		}
	}
}

// The public message must not reveal records; the detail is for logs.
func TestDNSMismatchKeepsRecordsOutOfMessage(t *testing.T) {
	r := &fakeResolver{ips: []netip.Addr{netip.MustParseAddr("10.1.2.3")}}
	res := dnsChecker(config.RecordA, []string{"192.0.2.1"}, r).Check(context.Background())
	if strings.Contains(res.Message, "10.1.2.3") || strings.Contains(res.Message, "192.0.2.1") {
		t.Errorf("message leaks records: %q", res.Message)
	}
	if !strings.Contains(res.Detail, "10.1.2.3") || !strings.Contains(res.Detail, "192.0.2.1") {
		t.Errorf("detail should name records: %q", res.Detail)
	}
}
