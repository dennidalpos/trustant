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
//
// Modified by the Trustant project: see oplugins/TRUSTANT-CHANGES.md.

import fs from "fs/promises";
import { commandArgs } from "./env_utils";
import { addActionToDeployInfo } from "./syncDeployInfo.js";
const { parse } = await import("shell-quote");

const MAINS = ["__main__.py", "index.js", "index.php", "main.go"];

const queue = [];
const activeDeployments = new Map();

let dryRun = false;

export function setDryRun(b) {
  dryRun = b;
}

export function isDryRun() {
  return dryRun;
}

async function exec(cmd) {
  console.log("$", cmd);
  // WHY: --dry-run used to run every command and record the actions as deployed.
  if (dryRun) {
    return;
  }
  const cmdArgs = commandArgs(cmd, parse);

  const proc = Bun.spawn(cmdArgs, {
    shell: true,
    env: process.env,
    cwd: process.env.OPS_PWD,
    stdio: ["inherit", "inherit", "inherit"],
  });
  const code = await proc.exited;
  if (code !== 0) {
    // cmd still holds the variable names: the values are secrets
    throw new Error(`command failed (${code}): ${cmd}`);
  }
}

async function extractArgs(files) {
  const res = [];
  for (const file of files) {
    if (await fs.exists(file)) {
      const fileContent = await fs.readFile(file, "utf-8");
      const lines = fileContent.split("\n");
      for (const line of lines) {
        // python style comment
        if (line.match(/^#[ ]?-{1,2}[^\s-].+/)) {
          res.push(line.trim().substring(1).trim());
        }
        // js style comment
        if (line.match(/^\/\/[ ]?-{1,2}[^\s-].+/)) {
          res.push(line.trim().substring(2).trim());
        }
      }
    }
  }
  return res;
}

const packageDone = new Set();

export async function deployPackage(pkg) {
  const ppath = `packages/${pkg}.args`;
  const pargs = await extractArgs([ppath]);
  const args = pargs.join(" ");
  const cmd = `ops package update ${pkg} ${args}`;
  if (!packageDone.has(cmd)) {
    await exec(cmd);
    packageDone.add(cmd);
  }
}

export async function buildZip(pkg, action) {
  await exec(`ops ide util zip A=${pkg}/${action}`);
  return `packages/${pkg}/${action}.zip`;
}

export async function buildAction(pkg, action) {
  await exec(`ops ide util action A=${pkg}/${action}`);
  return `packages/${pkg}/${action}.zip`;
}

export async function deployAction(artifact) {
  if (activeDeployments.has(artifact)) {
    queue.push(artifact);
    return;
  }

  const sp = artifact.split("/");
  const spData = sp[sp.length - 1].split(".");
  const name = spData[0];
  const typ = spData[1];
  const pkg = sp[1];

  activeDeployments.set(artifact, true);
  const indexInQueue = queue.indexOf(artifact);
  if (indexInQueue > -1) {
    console.log(`⚙️ Deploying ${artifact} (from queue: ${indexInQueue})`);
  }

  // WHY: an error of `ops package update` used to leave the artifact marked
  // active, so every later save of it only went to the queue and the action
  // was never deployed again until the watcher restarted.
  let failure;
  try {
    await deployPackage(pkg);

    let toInspect;
    if (typ === "zip") {
      const base = artifact.slice(0, -4);
      toInspect = MAINS.map((m) => `${base}/${m}`);
    } else {
      toInspect = [artifact];
    }

    const args = (await extractArgs(toInspect)).join(" ");
    const actionName = `${pkg}/${name}`;

    try {
      await exec(`ops action update ${actionName} ${artifact} ${args}`);
      // Undeploy removes what .ops/deployment.json lists: record the actions
      // deployed by the watcher or one by one, not only those of a scan.
      if (!dryRun) {
        addActionToDeployInfo(pkg, name);
      }
    } catch(error) {
      console.log("❌ cannot deploy", artifact, "Error:", error.message);
    }
  } catch (error) {
    failure = error;
  } finally {
    activeDeployments.delete(artifact);
  }

  // WHY: a failed package update returned before the queue was drained, so
  // the artifacts saved meanwhile were never deployed.
  if (queue.length > 0) {
    const nextArtifact = queue.shift();
    console.debug(`📦 deploying from queue artifact ${nextArtifact}`);
    try {
      await deploy(nextArtifact);
    } catch (error) {
      console.log("❌ cannot deploy", nextArtifact, "Error:", error.message);
    }
  }

  if (failure) {
    throw failure;
  }
}

/**
 * Deploy a `file`
 * @param file
 */
export async function deploy(file) {
  // Uncomment the lines below to test specific files
  // const file = "packages/deploy/hello.py";
  // const file = "packages/deploy/multi.zip";
  // const file = "packages/deploy/multi/__main__.py";
  // const file = "packages/deploy/multi/requirements.txt";

  const stat = await fs.stat(file);

  if (stat.isDirectory()) {
    for (const start of MAINS) {
      const sub = `${file}/${start}`;
      if (await fs.exists(sub)) {
        file = sub;
        break;
      }
    }
  }

  const sp = file.split("/");
  if (sp.length > 3) {
    await buildZip(sp[1], sp[2]);
    file = await buildAction(sp[1], sp[2]);
  }
  console.log(`Deploying ${file}`);
  await deployAction(file);
}

/**
 * Deploy a `manifest.yaml` file using `ops -wsk project`
 * @param artifact
 */
export async function deployProject(artifact) {
  if (await fs.exists(artifact)) {
    const manifestContent = await Bun.file(artifact).text();
    if (manifestContent.indexOf("packages:") !== -1) {
      await exec(`ops -wsk project deploy --manifest ${artifact}`);
    } else {
      console.log(
        `⚠️ Warning: it seems that the ${artifact} file is not a valid manifest file. Skipping`
      );
    }
  }
}
