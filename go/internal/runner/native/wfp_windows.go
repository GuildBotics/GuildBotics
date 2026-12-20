//go:build windows && amd64

package native

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"unsafe"

	"github.com/google/uuid"
	"golang.org/x/sys/windows"
)

// Layout of FWPM_FILTER0 and its inputs in the 64-bit Windows SDK.
type blob struct {
	size uint32
	data *byte
}
type wfpValue struct {
	kind  uint32
	value uintptr
}
type condition struct {
	field windows.GUID
	match uint32
	value wfpValue
}
type filter struct {
	key               windows.GUID
	name, description *uint16
	flags             uint32
	provider          *windows.GUID
	data              blob
	layer, subLayer   windows.GUID
	weight            wfpValue
	count             uint32
	conditions        *condition
	action            uint32
	actionKey         windows.GUID
	context           [2]uint64
	reserved          *windows.GUID
	id                uint64
	effectiveWeight   wfpValue
}

var (
	fwpm              = windows.NewLazySystemDLL("fwpuclnt.dll")
	engineOpen        = fwpm.NewProc("FwpmEngineOpen0")
	engineClose       = fwpm.NewProc("FwpmEngineClose0")
	transactionBegin  = fwpm.NewProc("FwpmTransactionBegin0")
	transactionCommit = fwpm.NewProc("FwpmTransactionCommit0")
	transactionAbort  = fwpm.NewProc("FwpmTransactionAbort0")
	filterGet         = fwpm.NewProc("FwpmFilterGetByKey0")
	filterAdd         = fwpm.NewProc("FwpmFilterAdd0")
	freeMemory        = fwpm.NewProc("FwpmFreeMemory0")
	ingress4          = guid("b2696ff6-774f-4554-9f7d-3da3945f8e85")
	ingress6          = guid("5ee314fc-7d8a-47f4-b7e3-291a36da4e12")
	universal         = guid("eebecc03-ced4-4380-819a-2734397b2b74")
	switchID          = guid("c4a414ba-437b-4de6-9946-d99c1b95b312")
	sourceNIC         = guid("e6b040a2-edaf-4c36-908b-f2f58ae43807")
	destination       = guid("2d79133b-b390-45c6-8699-acaceaafed33")
)

func guid(id string) windows.GUID {
	g, err := windows.GUIDFromString("{" + id + "}")
	if err != nil {
		panic(err)
	}
	return g
}

const (
	byteBlob      = 12
	addressMask   = 256
	blockAction   = 0x1001
	filterMissing = 0x80320003
)

type v4Mask struct{ address, mask uint32 }

// Conditions use equal matches. The two pointed-to values are kept alive
// by the caller until the transaction is complete.
func (f *filter) matches(other *filter) bool {
	if other == nil || f.key != other.key || other.flags != 0 || f.layer != other.layer || f.subLayer != other.subLayer || other.action != blockAction || other.count != f.count || other.conditions == nil {
		return false
	}
	actual := unsafe.Slice(other.conditions, other.count)
	for _, want := range unsafe.Slice(f.conditions, f.count) {
		if !slices.ContainsFunc(actual, func(c condition) bool {
			if c.field != want.field || c.match != 0 || c.value.kind != want.value.kind {
				return false
			}
			a, b := *(*unsafe.Pointer)(unsafe.Pointer(&c.value.value)), *(*unsafe.Pointer)(unsafe.Pointer(&want.value.value))
			switch c.value.kind {
			case byteBlob:
				if a == nil || b == nil {
					return false
				}
				x, y := (*blob)(a), (*blob)(b)
				return x.size == y.size && x.data != nil && bytes.Equal(unsafe.Slice(x.data, x.size), unsafe.Slice(y.data, y.size))
			case addressMask:
				return a != nil && b != nil && *(*v4Mask)(a) == *(*v4Mask)(b)
			default:
				return byte(c.value.value) == byte(want.value.value)
			}
		}) {
			return false
		}
	}
	return true
}

func (f *filter) check(engine uintptr, added *bool) error {
	var got *filter
	code, _, _ := filterGet.Call(engine, uintptr(unsafe.Pointer(&f.key)), uintptr(unsafe.Pointer(&got)))
	if uint32(code) == filterMissing && added != nil {
		code, _, _ = filterAdd.Call(engine, uintptr(unsafe.Pointer(f)), 0, 0)
		if code != 0 {
			return fmt.Errorf("FwpmFilterAdd0: %w", windows.Errno(code))
		}
		*added = true
		return nil
	}
	if code != 0 {
		return fmt.Errorf("FwpmFilterGetByKey0: %w", windows.Errno(code))
	}
	defer freeMemory.Call(uintptr(unsafe.Pointer(&got)))
	if !f.matches(got) {
		return fmt.Errorf("WFP %s (%#x / %d): %w", f.key, got.flags, got.count, windows.ERROR_INVALID_DATA)
	}
	return nil
}

func ruleKey(key uuid.UUID, prefix netip.Prefix) windows.GUID {
	return guid(uuid.NewSHA1(key, []byte("GuildBotics/CI/"+prefix.String())).String())
}

// An ordinary (non-dynamic) session leaves the rules in place after a
// crash. No job removes a rule, including when it finds a conflicting one.
func guardSwitch(id string, networks []netip.Prefix, fresh bool) (err error) {
	key, err := uuid.Parse(id)
	if err != nil || key == uuid.Nil {
		return windows.ERROR_INVALID_DATA
	}
	var engine uintptr
	code, _, _ := engineOpen.Call(0, 10, 0, 0, uintptr(unsafe.Pointer(&engine)))
	if code != 0 {
		return windows.Errno(code)
	}
	defer engineClose.Call(engine)
	if code, _, _ = transactionBegin.Call(engine, 0); code != 0 {
		return windows.Errno(code)
	}
	defer func() {
		if err != nil {
			transactionAbort.Call(engine)
		}
	}()
	var rules []filter
	var installed []netip.Prefix
	name, _ := windows.UTF16PtrFromString("GuildBotics Windows CI")
	// WFP compares the switch GUID as bytes: uppercase UTF-16, no braces or terminator.
	text, _ := windows.UTF16FromString(strings.ToUpper(key.String()))
	var pinned runtime.Pinner
	defer pinned.Unpin()
	data := &blob{uint32((len(text) - 1) * 2), (*byte)(unsafe.Pointer(&text[0]))}
	pinned.Pin(data)
	pinned.Pin(data.data)
	for _, prefix := range networks {
		conditions := []condition{
			{field: switchID, value: wfpValue{byteBlob, uintptr(unsafe.Pointer(data))}},
			{field: sourceNIC, value: wfpValue{1, 1}},
		}
		layer := ingress6
		var mask v4Mask
		if prefix.Addr().Is4() {
			pinned.Pin(&mask)
			layer = ingress4
			addr := prefix.Masked().Addr().As4()
			mask = v4Mask{binary.BigEndian.Uint32(addr[:]), ^uint32(0) << (32 - prefix.Bits())}
			conditions = append(conditions, condition{field: destination, value: wfpValue{addressMask, uintptr(unsafe.Pointer(&mask))}})
		}
		f := filter{key: ruleKey(key, prefix), name: name,
			layer: layer, subLayer: universal, action: blockAction, count: uint32(len(conditions)), conditions: &conditions[0]}
		rules = append(rules, f)
		var added bool
		err = f.check(engine, &added)
		if added {
			installed = append(installed, prefix)
		}
		runtime.KeepAlive(data)
		runtime.KeepAlive(&mask)
		if err != nil {
			return fmt.Errorf("WFP %s: %w", prefix, err)
		}
	}
	if code, _, _ = transactionCommit.Call(engine); code != 0 {
		return windows.Errno(code)
	}
	// Re-read committed filters before permitting an endpoint on the switch.
	for i := range rules {
		if err := rules[i].check(engine, nil); err != nil {
			if fresh {
				err = errors.Join(err, removeRules(engine, key, installed))
			}
			return err
		}
	}
	return nil
}

// Include directly attached public subnets and addresses in addition to
// private, special-use and multicast destinations. IPv6 is denied as a whole.
func blockedDestinations() ([]netip.Prefix, error) {
	routes, err := localRoutes()
	if err != nil {
		return nil, err
	}
	prefixes := map[netip.Prefix]bool{}
	for _, v := range strings.Fields("::/0 0.0.0.0/8 10.0.0.0/8 100.64.0.0/10 127.0.0.0/8 169.254.0.0/16 172.16.0.0/12 192.0.0.0/24 192.0.2.0/24 192.88.99.0/24 192.168.0.0/16 198.18.0.0/15 198.51.100.0/24 203.0.113.0/24 224.0.0.0/3") {
		prefixes[netip.MustParsePrefix(v)] = true
	}
	for _, p := range routes {
		prefixes[p] = true
	}
	var result []netip.Prefix
	for p := range prefixes {
		result = append(result, p)
	}
	return result, nil
}

func localRoutes() ([]netip.Prefix, error) {
	var table *windows.MibIpForwardTable2
	if err := windows.GetIpForwardTable2(windows.AF_INET, &table); err != nil {
		return nil, err
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))
	var routes []netip.Prefix
	for _, row := range table.Rows() {
		p := row.DestinationPrefix
		if p.PrefixLength == 0 || row.NextHop.Data[0] != 0 {
			continue
		}
		ip := (*windows.RawSockaddrInet4)(unsafe.Pointer(&p.Prefix)).Addr
		routes = append(routes, netip.PrefixFrom(netip.AddrFrom4(ip), int(p.PrefixLength)).Masked())
	}

	return routes, nil
}

func removeRules(engine uintptr, key uuid.UUID, networks []netip.Prefix) error {
	var err error
	remove := fwpm.NewProc("FwpmFilterDeleteByKey0")
	for _, p := range networks {
		k := ruleKey(key, p)
		code, _, _ := remove.Call(engine, uintptr(unsafe.Pointer(&k)))
		if code != 0 && uint32(code) != filterMissing {
			err = errors.Join(err, windows.Errno(code))
		}
	}
	return err
}
