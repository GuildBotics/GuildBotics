package loopbackauth

import (
	"fmt"
	"net/http"
)

// RouteAuth is the credential a route admits. Permissions within a member
// route remain the domain's (for example agent-only or runner-only writes).
// The zero value is no classification, which Handle refuses.
type RouteAuth int

const (
	OwnerSession RouteAuth = iota + 1
	MemberSession
	RunnerBearer
	Session
	OwnerOrMember
	MachineMember
	BackupMachine
	AnyMachine
	Basic
	HookSecret
	Public
)

var routeAuthNames = [...]string{"", "OwnerSession", "MemberSession", "RunnerBearer", "Session",
	"OwnerOrMember", "MachineMember", "BackupMachine", "AnyMachine", "Basic", "HookSecret", "Public"}

func (a RouteAuth) String() string {
	if a < OwnerSession || a > Public {
		return fmt.Sprintf("RouteAuth(%d)", int(a))
	}
	return routeAuthNames[a]
}

// Route is a registered method and path with its classification. A
// service keeps its routes in one table, registers them with Handle and
// lists them from the same table.
type Route struct {
	// Method is "GET", "POST" and so on, or "" for every method. A GET
	// route also answers HEAD.
	Method string
	// Path is an http.ServeMux path, such as `/members/{id}` or
	// `/git/{rest...}`.
	Path    string
	Auth    RouteAuth
	Handler http.Handler
}

// Handle registers routes on mux under prefix. Each handler is wrapped by
// wrap with its route, so authentication applies to the registered routes
// only. It panics on an unclassified route.
func Handle(mux *http.ServeMux, prefix string, routes []Route, wrap func(Route, http.Handler) http.Handler) {
	for _, route := range routes {
		if route.Auth < OwnerSession || route.Auth > Public {
			panic(fmt.Sprintf("loopbackauth: %s %s%s is not classified", route.Method, prefix, route.Path))
		}
		handler := wrap(route, route.Handler)
		pattern := prefix + route.Path
		if route.Method != "" {
			pattern = route.Method + " " + pattern
		}
		mux.Handle(pattern, handler)
	}
}
