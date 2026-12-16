//go:build darwin && cgo && !client_keychain

package keychain

/*
#cgo CFLAGS: -Wno-deprecated-declarations
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <Security/Security.h>

// The user's default keychain, which keyring 3.6.3 searches and writes.
static OSStatus gb_keychain(SecKeychainRef *keychain) {
	return SecKeychainCopyDomainDefault(kSecPreferencesDomainUser, keychain);
}

// gb_find leaves length and data alone when they are NULL, without reading
// the value.
static OSStatus gb_find(const char *service, UInt32 serviceLength,
		const char *account, UInt32 accountLength,
		UInt32 *length, void **data, SecKeychainItemRef *item) {
	SecKeychainRef keychain = NULL;
	OSStatus status = gb_keychain(&keychain);
	if (status == errSecSuccess) {
		status = SecKeychainFindGenericPassword(keychain, serviceLength, service,
			accountLength, account, length, data, item);
		CFRelease(keychain);
	}
	return status;
}

static OSStatus gb_add(const char *service, UInt32 serviceLength,
		const char *account, UInt32 accountLength,
		const void *value, UInt32 valueLength) {
	SecKeychainRef keychain = NULL;
	OSStatus status = gb_keychain(&keychain);
	if (status == errSecSuccess) {
		status = SecKeychainAddGenericPassword(keychain, serviceLength, service,
			accountLength, account, valueLength, value, NULL);
		CFRelease(keychain);
	}
	return status;
}

static void gb_release(SecKeychainItemRef item) {
	if (item != NULL) {
		CFRelease(item);
	}
}
*/
import "C"

import (
	"unicode/utf8"
	"unsafe"
)

const (
	errSecItemNotFound          = -25300
	errSecInteractionNotAllowed = -25308 // the keychain is locked and may not prompt
)

// OS is the generic password in the user's default keychain whose service
// (the item's name) and account are these.
func OS(service, account string) Item { return macItem{service, account} }

type macItem struct{ service, account string }

// find is the item and, when read is set, its value. The caller releases the item.
func (i macItem) find(read bool) ([]byte, C.SecKeychainItemRef, int32) {
	service, serviceLength := cBytes(i.service)
	account, accountLength := cBytes(i.account)
	var item C.SecKeychainItemRef
	var length C.UInt32
	var data unsafe.Pointer
	lengthOut, dataOut := (*C.UInt32)(nil), (*unsafe.Pointer)(nil)
	if read {
		lengthOut, dataOut = &length, &data
	}
	status := C.gb_find((*C.char)(service), serviceLength, (*C.char)(account), accountLength,
		lengthOut, dataOut, &item)
	var value []byte
	if data != nil {
		value = C.GoBytes(data, C.int(length))
		C.SecKeychainItemFreeContent(nil, data)
	}
	return value, item, int32(status)
}

func (i macItem) add(value string) int32 {
	service, serviceLength := cBytes(i.service)
	account, accountLength := cBytes(i.account)
	data, length := cBytes(value)
	return int32(C.gb_add((*C.char)(service), serviceLength, (*C.char)(account), accountLength, data, length))
}

func (i macItem) Read() (string, bool, error) {
	value, item, status := i.find(true)
	C.gb_release(item)
	switch {
	case status == errSecItemNotFound:
		return "", false, nil
	case status != 0:
		return "", false, macFailure(status)
	case !utf8.Valid(value):
		return "", false, ErrUnavailable
	}
	return string(value), true, nil
}

// Create only adds: adding fails on an existing item instead of updating it.
func (i macItem) Create(value string) error { return macFailure(i.add(value)) }

// Set modifies the found item's value, or adds the item when the search fails.
func (i macItem) Set(value string) error {
	_, item, status := i.find(false)
	defer C.gb_release(item)
	if status != 0 {
		return macFailure(i.add(value))
	}
	data, length := cBytes(value)
	return macFailure(int32(C.SecKeychainItemModifyAttributesAndData(item, nil, length, data)))
}

func (i macItem) Delete() error {
	_, item, status := i.find(false)
	defer C.gb_release(item)
	switch status {
	case errSecItemNotFound:
		return nil
	case 0:
		status = int32(C.SecKeychainItemDelete(item))
	}
	return macFailure(status)
}

// cBytes passes s's bytes to C without a copy; C reads them during the call only.
func cBytes(s string) (unsafe.Pointer, C.UInt32) {
	return unsafe.Pointer(unsafe.StringData(s)), C.UInt32(len(s))
}

func macFailure(status int32) error {
	switch status {
	case 0:
		return nil
	case errSecInteractionNotAllowed:
		return ErrLocked
	}
	return ErrUnavailable
}
