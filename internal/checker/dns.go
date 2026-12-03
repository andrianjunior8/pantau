package checker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/andrianjunior8/pantau/internal/config"
)

// resolver is the subset of *net.Resolver a DNS check needs, so tests can
// answer without a network.
type resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
	LookupCNAME(ctx context.Context, host string) (string, error)
	LookupMX(ctx context.Context, name string) ([]*net.MX, error)
	LookupNS(ctx context.Context, name string) ([]*net.NS, error)
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

// DNS resolves a record and, optionally, checks that every expected value
// is among the answers. Extra answers are fine: round-robin and CDNs add
// records the owner does not control.
type DNS struct {
	Host       string
	RecordType string
	Expected   []string // normalized like the answers
	Resolver   resolver
}

func newDNS(m config.MonitorConfig) *DNS {
	d := &DNS{Host: m.Target, RecordType: m.RecordType, Resolver: net.DefaultResolver}
	for _, e := range m.ExpectedRecords {
		d.Expected = append(d.Expected, normalizeRecord(m.RecordType, e))
	}
	if m.Resolver != "" {
		d.Resolver = fixedResolver(m.Resolver)
	}
	return d
}

// fixedResolver asks one DNS server (host:port) instead of the system's.
func fixedResolver(addr string) *net.Resolver {
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}
}

// Check implements Checker.
func (d *DNS) Check(ctx context.Context) Result {
	start := time.Now()
	res := Result{CheckedAt: start}

	records, err := d.lookup(ctx)
	res.Latency = time.Since(start)
	if err != nil {
		res.Status = StatusDown
		res.Message = describeDNS(err)
		res.Detail = err.Error()
		return res
	}
	if len(records) == 0 {
		res.Status = StatusDown
		res.Message = fmt.Sprintf("no %s records", d.RecordType)
		return res
	}
	if missing := missingRecords(d.Expected, records); len(missing) > 0 {
		res.Status = StatusDown
		res.Message = fmt.Sprintf("expected %s %s missing", d.RecordType, plural(len(missing), "record"))
		res.Detail = fmt.Sprintf("%s: missing %v, got %v", res.Message, missing, records)
		return res
	}
	res.Status = StatusUp
	res.Message = fmt.Sprintf("%d %s %s", len(records), d.RecordType, plural(len(records), "record"))
	return res
}

// lookup returns the answers, normalized for comparison.
func (d *DNS) lookup(ctx context.Context) ([]string, error) {
	var records []string
	switch d.RecordType {
	case config.RecordA, config.RecordAAAA:
		network := "ip4"
		if d.RecordType == config.RecordAAAA {
			network = "ip6"
		}
		addrs, err := d.Resolver.LookupNetIP(ctx, network, d.Host)
		if err != nil {
			return nil, err
		}
		for _, a := range addrs {
			records = append(records, a.Unmap().String())
		}
	case config.RecordCNAME:
		// Go follows the chain and returns the final canonical name.
		name, err := d.Resolver.LookupCNAME(ctx, d.Host)
		if err != nil {
			return nil, err
		}
		records = []string{name}
	case config.RecordMX:
		mxs, err := d.Resolver.LookupMX(ctx, d.Host)
		if err != nil {
			return nil, err
		}
		for _, mx := range mxs {
			records = append(records, mx.Host)
		}
	case config.RecordNS:
		nss, err := d.Resolver.LookupNS(ctx, d.Host)
		if err != nil {
			return nil, err
		}
		for _, ns := range nss {
			records = append(records, ns.Host)
		}
	case config.RecordTXT:
		txts, err := d.Resolver.LookupTXT(ctx, d.Host)
		if err != nil {
			return nil, err
		}
		records = txts
	default:
		return nil, fmt.Errorf("unsupported record type %q", d.RecordType)
	}
	for i, r := range records {
		records[i] = normalizeRecord(d.RecordType, r)
	}
	return records, nil
}

// normalizeRecord makes equal records compare equal: IPs in canonical form,
// names lowercase without the trailing dot. TXT values are compared as is.
func normalizeRecord(recordType, value string) string {
	switch recordType {
	case config.RecordA, config.RecordAAAA:
		if a, err := netip.ParseAddr(value); err == nil {
			return a.Unmap().String()
		}
		return value
	case config.RecordTXT:
		return value
	default:
		return strings.TrimSuffix(strings.ToLower(value), ".")
	}
}

func missingRecords(expected, got []string) []string {
	var missing []string
	for _, e := range expected {
		if !slices.Contains(got, e) {
			missing = append(missing, e)
		}
	}
	return missing
}

func describeDNS(err error) string {
	var dnsErr *net.DNSError
	switch {
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		return "DNS record not found"
	case errors.As(err, &dnsErr) && dnsErr.IsTimeout:
		return "timeout"
	default:
		return Describe(err)
	}
}
