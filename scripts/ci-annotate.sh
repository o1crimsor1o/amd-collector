#!/bin/sh
# Post the end of a build log as one GitHub Actions error annotation, so a
# failure is readable from the PR page and the public API without opening logs.
#   scripts/ci-annotate.sh TITLE LOGFILE [LINES]
title=$1 log=$2 lines=${3:-60}
[ -f "$log" ] || { echo "::error title=$title::no log file $log"; exit 0; }
# Workflow commands need %, CR and LF escaped; join the lines with %0A.
msg=$(tail -n "$lines" "$log" | sed -e 's/%/%25/g' -e 's/\r/%0D/g' | awk 'BEGIN{ORS="%0A"} {print}')
echo "::error title=$title::$msg"
