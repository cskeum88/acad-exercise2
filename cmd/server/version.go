package main

// version names this build. make release sets it (-ldflags "-X main.version=...");
// a build on a developer PC is "dev". The install script uses it as the
// name of the release directory on the server.
var version = "dev"
