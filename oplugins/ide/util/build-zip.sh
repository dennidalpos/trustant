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

# Builds the zip of a multi-file action from its folder and the environment in it.
# WHY: always a new archive. `7zz a` on an existing one fails with E_NOTIMPL when
# it holds a file of more than about 500 KB once compressed, and keeps the files
# deleted meanwhile.
# WHY: 7zz follows links. The runtime uses its own interpreter, and lib64 is a
# second copy of every package.
DIR="${1:?directory}"
ZIP="${2:?zip file}"
cd "$DIR" || exit 1
rm -f "$ZIP"
exec 7zz a "$ZIP" -tzip * \
  '-x!requirements.txt' \
  '-x!virtualenv/lib64' \
  '-x!virtualenv/bin/python' '-x!virtualenv/bin/python3' '-x!virtualenv/bin/python3.*' >/dev/null
