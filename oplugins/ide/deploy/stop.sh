#!/bin/bash
# Licensed to the Apache Software Foundation (ASF) under one
# or more contributor license agreements.  See the NOTICE file
# distributed with this work for additional information
# regarding copyright ownership.  The ASF licenses this file
# to you under the Apache License, Version 2.0 (the
# "License"); you may not use this file except in compliance
# with the License.  You may obtain a copy of the License at
#
#   http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing,
# software distributed under the License is distributed on an
# "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
# KIND, either express or implied.  See the License for the
# specific language governing permissions and limitations
# under the License.
#
# Added by the Trustant project: see oplugins/TRUSTANT-CHANGES.md.

# Ends the deployer or the watcher recorded in a pid file, then removes the file.
# WHY: the file outlives a stop of the machine, and its number can then belong to
# any other process: only `bun .../ide/deploy/index.js` (index.js in this folder)
# is ended.
PIDFILE="${1:?pid file}"
test -e "$PIDFILE" || exit 0
PID=$(cat "$PIDFILE")
case "$PID" in
  ''|*[!0-9]*) ;;
  *)
    case "$(ps -p "$PID" -o args= 2>/dev/null)" in
      bun\ */ide/deploy/index.js\ *|*/bun\ */ide/deploy/index.js\ *)
        echo "Found previous deploy pid: $PID"
        kill "$PID"
        ;;
    esac
    ;;
esac
rm -f "$PIDFILE"
