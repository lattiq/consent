#!/bin/sh
# Compiles the library and its tests with the JDK alone and runs them.
set -eu
cd "$(dirname "$0")"
JAVAC="${JAVA_HOME:+$JAVA_HOME/bin/}javac"
JAVA="${JAVA_HOME:+$JAVA_HOME/bin/}java"
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
"$JAVAC" -Xlint:all --release 17 -d "$out" $(find src -name '*.java')
"$JAVA" -cp "$out" com.lattiq.consent.Tests
