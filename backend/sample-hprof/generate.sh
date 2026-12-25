#!/bin/sh
# Regenerates sample.hprof and demo.hprof from src/. Needs JDK 21 or later.
#
# A heap dump contains the JVM's system properties and may contain its
# environment: user name, home directory, paths. So the JVM gets an empty
# environment and neutral properties, and a dump that still mentions this user,
# home directory or host is not kept.
#
# The dump also names the JDK's directory. Use a JDK outside your home directory.
set -eu
: "${JAVA_HOME:?set JAVA_HOME to a JDK outside your home directory}"
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d "${WORK_DIR:-/tmp}/dumps.XXXXXX")
trap 'rm -rf "$work"' EXIT

mkdir "$work/classes"
"$JAVA_HOME/bin/javac" -d "$work/classes" "$here"/src/*.java

generate() { # main class, file name
    (cd "$work" && env -i "$JAVA_HOME/bin/java" -Xmx256m -XX:+UseSerialGC \
        -Duser.name=demo -Duser.home=/home/demo -Duser.dir=/home/demo \
        -Duser.language=en -Duser.country=US -Djava.io.tmpdir=/tmp -Djava.library.path=/usr/lib \
        -cp "$work/classes" "$1" "$work/$2")
    for private in "$(id -un)" "$HOME" "$(hostname)" "$(hostname | cut -d. -f1)"; do
        if LC_ALL=C grep -aiqF -- "$private" "$work/$2"; then
            echo "$2 mentions \"$private\"; not kept" >&2
            exit 1
        fi
    done
}

generate HeapDumpGenerator sample.hprof
generate DemoShop demo.hprof
mv "$work/sample.hprof" "$work/demo.hprof" "$here/"
