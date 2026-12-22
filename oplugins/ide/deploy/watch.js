// Licensed to the Apache Software Foundation (ASF) under one
// or more contributor license agreements.  See the NOTICE file
// distributed with this work for additional information
// regarding copyright ownership.  The ASF licenses this file
// to you under the Apache License, Version 2.0 (the
// "License"); you may not use this file except in compliance
// with the License.  You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing,
// software distributed under the License is distributed on an
// "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
// KIND, either express or implied.  See the License for the
// specific language governing permissions and limitations
// under the License.

// Modified by the Trustant project: see oplugins/TRUSTANT-CHANGES.md.

const SKIPDIR = ["virtualenv", "node_modules", "__pycache__"];

import {watch} from 'chokidar';
import {existsSync} from 'fs';
import {resolve} from 'path';
import {deploy} from './deploy.js';
import {logs, serve} from './client.js';

import process from 'process';

export let globalWatcher;

export const watcherOptions = {
  persistent: true,
  ignoreInitial: true,
  recursive: true,
  // WHY: MCP scaffold/service tools rewrite generated wrappers in multiple
  // writes. Deploying the first partial write can miss #--kind and produce an
  // invalid ZIP update, so wait for the file to remain stable before reading it.
  awaitWriteFinish: {
    stabilityThreshold: 500,
    pollInterval: 100,
  },
  atomic: 250,
  ignored: (file) => shouldIgnoreFile(file),
};


/**
 * This function will return true when the file should
 * be ignored by fs watcher or the deployer
 * @param path
 * @returns {*|boolean}
 */
export function shouldIgnoreFile(path) {
  return path.endsWith('.zip') || /\.tmp\d*$/.test(path);
}

/**
 * Tells whether a watcher event on `src` (a path relative to the
 * application root) should deploy it. A file created while devel runs
 * (`add`, a new action or a new package) is deployed like a changed one.
 * Files that are not inside a package, and dotfiles beside the actions
 * (such as `.gitkeep`), are not actions.
 * @param changeType
 * @param src
 * @returns {boolean}
 */
export function shouldDeploy(changeType, src) {
  if (changeType !== 'change' && changeType !== 'add') return false;
  if (!src || src.endsWith('/')) return false;
  const parts = src.split('/');
  if (parts.length < 3) return false;
  if (parts.length === 3 && parts[2].startsWith('.')) return false;
  for (const dir of parts.slice(0, -1)) {
    if (SKIPDIR.includes(dir)) return false;
  }
  return !shouldIgnoreFile(src);
}

// Time to collect the changes that belong together, such as the files of a
// new action, before their deploy starts.
const GROUP_DELAY = 300;

// The files changed since the last deploy started, for each action waiting for
// a deploy or being deployed.
const changedFiles = new Map();

/**
 * Deploy the action of `src`, one deploy at a time for each action.
 *
 * WHY: every file event used to start its own deploy, so the files of a new
 * action were packaged twice at once in the same folder, and one of the two
 * failed with "File exists". A file changed during a deploy is deployed after
 * it. Different actions still go in parallel.
 * @param src
 */
async function deployInTurn(src) {
  // An action in a folder is packages/<package>/<action>/..., a single file
  // is an action by itself.
  const action = src.split('/').slice(0, 3).join('/');
  if (changedFiles.has(action)) {
    changedFiles.get(action).add(src);
    return;
  }

  const changed = new Set([src]);
  changedFiles.set(action, changed);
  try {
    while (changed.size > 0) {
      await new Promise((done) => setTimeout(done, GROUP_DELAY));
      // Any file of the action deploys it whole; skip those removed meanwhile.
      const file = [...changed].find((path) => existsSync(path));
      changed.clear();
      if (!file) continue;
      try {
        await deploy(file);
      } catch (error) {
        console.error(error);
      }
    }
  } finally {
    changedFiles.delete(action);
  }
}

/**
 * This function will receive fs watcher events and
 * decide if the file should be deployed
 *
 * @param changeType
 * @param path
 */
export async function checkAndDeploy(changeType, path) {
  console.log(`(checkAndDeploy) > ${changeType} ${path}`);
  path = resolve(path);
  if (shouldIgnoreFile(path)) return;
  const curDirLen = process.cwd().length + 1;
  const src = path.slice(curDirLen);

  if (!shouldDeploy(changeType, src)) return;

  console.log(`(checkAndDeploy -> deploy) > ${changeType} ${path}`);
  await deployInTurn(src);
}

/**
 * Called by `watchAndDeploy`, this function will install
 * a filesystem watcher on packages dir and catch every
 * event and send them to `checkAndDeploy`
 * @returns {Promise<unknown>}
 */
async function redeploy() {
  console.log("> Watching:");
  globalWatcher = watch('packages', watcherOptions);


  globalWatcher.on('all', async (event, path) => {
    try {
      await checkAndDeploy(event, path);
    } catch (error) {
      console.error(error);
    }
  });

  return new Promise((resolve, reject) => {
    globalWatcher.on('error', reject);
  });
}

/**
 * This function is the entry point and is called when
 * the program is started with the watch flag on
 */
export async function watchAndDeploy() {
  await serve();
  await logs();

  try {
    await redeploy();
  }
  catch(error) {
    console.error("Watcher failed:", error);
  };
}
