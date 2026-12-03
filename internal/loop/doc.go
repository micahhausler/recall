// Package loop runs the learning loop's steps: the observe pass, the rules
// sync, the reduce and apply, their run directories, and the store's
// proposing-machine claim. It never prints or exits, and only cmd/recall
// imports it.
package loop
