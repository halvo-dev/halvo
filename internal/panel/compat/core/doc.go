// Package core is what every route of the compatible API shares (SPEC-0016,
// TASK-0527): the dialect of a request, the router over the route inventory,
// the checks of the key and its permissions, the parser of query and body
// within the limits of D22, includes, pages, and the answers and errors in
// the shape of Pterodactyl and Pelican.
//
// A request never leaves this package for the native API (D3), and nothing
// here reads a cookie (D1): a browser session cannot act through it.
package core
