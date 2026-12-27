// Package localflow prepares a flow file so that the embedded engine can run it
// on this machine alone: it finds the functions that the file calls, refuses the
// steps that need Echopoint, reads the values of the run and keeps its files.
// Nothing here calls the API.
package localflow
