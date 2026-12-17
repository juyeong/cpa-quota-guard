package main

/*
#include "abi.h"
*/
import "C"

import (
	"encoding/json"
	"errors"
	"math"
	"sync"
	"unsafe"
)

const abiVersion = 1

var native struct {
	sync.Mutex
	instance *plugin
}

func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.cliproxy_host_api, api *C.cliproxy_plugin_api) C.int {
	if host == nil || api == nil || host.abi_version != abiVersion || host.call == nil || host.free_buffer == nil {
		return 1
	}

	native.Lock()
	defer native.Unlock()
	if native.instance != nil {
		return 1
	}
	native.instance = &plugin{host: nativeHost{host}}
	C.quota_guard_init_api(api, abiVersion)
	return 0
}

//export quotaGuardCall
func quotaGuardCall(method *C.char, request *C.uint8_t, size C.size_t, out *C.cliproxy_buffer) (code C.int) {
	if out == nil {
		return 1
	}
	out.ptr, out.len = nil, 0
	defer func() {
		if recover() != nil {
			writeResponse(out, errorEnvelope("plugin_error", "Quota Guard call failed"))
			code = 1
		}
	}()
	if method == nil || size > math.MaxInt32 || (size != 0 && request == nil) {
		writeResponse(out, errorEnvelope("invalid_request", "Invalid Quota Guard ABI request"))
		return 1
	}
	native.Lock()
	instance := native.instance
	native.Unlock()
	if instance == nil {
		writeResponse(out, errorEnvelope("plugin_error", "Quota Guard is not initialized"))
		return 1
	}
	var raw []byte
	if size != 0 {
		raw = C.GoBytes(unsafe.Pointer(request), C.int(size))
	}
	body, err := instance.call(C.GoString(method), raw)
	if err != nil {
		writeResponse(out, errorEnvelope(err.Code, err.Message))
		return 1
	}
	writeResponse(out, body)
	return 0
}

//export quotaGuardFree
func quotaGuardFree(ptr unsafe.Pointer, _ C.size_t) { C.free(ptr) }

//export quotaGuardShutdown
func quotaGuardShutdown() {
	native.Lock()
	defer native.Unlock()
	if native.instance != nil {
		native.instance.shutdown()
		native.instance = nil
	}
}

func writeResponse(out *C.cliproxy_buffer, body []byte) {
	out.ptr = C.CBytes(body)
	out.len = C.size_t(len(body))
}

type nativeHost struct{ api *C.cliproxy_host_api }

func (h nativeHost) Call(method string, payload json.RawMessage) (json.RawMessage, error) {
	name := C.CString(method)
	defer C.free(unsafe.Pointer(name))
	var request unsafe.Pointer
	if len(payload) != 0 {
		request = C.CBytes(payload)
		defer C.free(request)
	}
	var reply C.cliproxy_buffer
	code := C.quota_guard_host_call(h.api, name, (*C.uint8_t)(request), C.size_t(len(payload)), &reply)
	if reply.ptr == nil {
		return nil, errors.New("CPA host callback returned no response")
	}
	defer C.quota_guard_host_free(h.api, reply)
	if reply.len == 0 || reply.len > math.MaxInt32 {
		return nil, errors.New("CPA host callback response has an invalid size")
	}
	var env envelope
	if err := json.Unmarshal(C.GoBytes(reply.ptr, C.int(reply.len)), &env); err != nil {
		return nil, errors.New("CPA host callback returned an invalid response")
	}
	if code != 0 || !env.OK || len(env.Result) == 0 {
		return nil, errors.New("CPA host callback failed")
	}
	return env.Result, nil
}
