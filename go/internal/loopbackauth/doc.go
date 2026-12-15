// Package loopbackauth is the web authentication of a single-owner service on
// a loopback address, shared by Branvil and GuildBotics, which keep their own
// records of tokens and sessions: whoever can read the owner's token file on
// the machine is the owner, a browser gets its session cookie from a
// single-use entry link, and remote machines need explicit approval.
//
// The package knows neither service.
package loopbackauth
