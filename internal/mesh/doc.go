// Package mesh links benchhub hubs, so that a board on another hub can be
// used as hub/board. This part is the route table: a path vector of hubs,
// as in BGP. A route says "hub X is reachable through the neighbour that
// sent it, by this path". The table does no I/O.
package mesh
