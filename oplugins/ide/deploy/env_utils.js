/*
 * Licensed to the Apache Software Foundation (ASF) under one
 * or more contributor license agreements.  See the NOTICE file
 * distributed with this work for additional information
 * regarding copyright ownership.  The ASF licenses this file
 * to you under the Apache License, Version 2.0 (the
 * "License"); you may not use this file except in compliance
 * with the License.  You may obtain a copy of the License at
 *
 *   http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing,
 * software distributed under the License is distributed on an
 * "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
 * KIND, either express or implied.  See the License for the
 * specific language governing permissions and limitations
 * under the License.
 *
 * Modified by the Trustant project: see oplugins/TRUSTANT-CHANGES.md.
 */

/**
 * Expand the variables of a command line.
 * `mark` receives every value taken from the environment, and whether it stands
 * inside double quotes, and returns the text to insert.
 */
export function expandEnv(str, env = process.env, mark = (value) => value) {
  // Stato per sapere se siamo dentro apici singoli
  let inSingleQuotes = false;
  let inDoubleQuotes = false;
  let result = "";
  let i = 0;

  while (i < str.length) {
    const ch = str[i];

    // An escaped double quote neither opens nor closes a string
    if (ch === "\\" && str[i + 1] === '"' && !inSingleQuotes) {
      result += '\\"';
      i += 2;
      continue;
    }

    if (ch === '"' && !inSingleQuotes) {
      inDoubleQuotes = !inDoubleQuotes;
    }

    // Toggle apici singoli (niente espansione all'interno)
    if (ch === "'" && !inDoubleQuotes) {
      inSingleQuotes = !inSingleQuotes;
      result += ch;
      i++;
      continue;
    }

    // Espansione variabile
    if (ch === "$" && !inSingleQuotes) {
      if (str[i + 1] === "{") {
        // Forma ${...}
        const end = str.indexOf("}", i + 2);
        if (end === -1) {
          result += ch; // niente chiusura, lasciamo così
          i++;
          continue;
        }
        const expr = str.slice(i + 2, end);
        const match = expr.match(/^([A-Za-z_][A-Za-z0-9_]*)(?:(:-|:=)(.*))?$/);

        if (match) {
          const [, name, op, def] = match;
          let val = env[name];
          let fromEnv = true;
          if ((op === ":-" && (!val || val === "")) || (op === ":=" && (!val || val === ""))) {
            val = def ?? "";
            fromEnv = false;
            if (op === ":=") env[name] = val; // assegna
          }
          result += fromEnv ? mark(val ?? "", inDoubleQuotes) : val;
        } else {
          result += "${" + expr + "}";
        }
        i = end + 1;
      } else {
        // Forma $VAR o variabili speciali
        const varMatch = str.slice(i + 1).match(/^([A-Za-z_][A-Za-z0-9_]*|[0-9@#?$*!-])/);
        if (varMatch) {
          const name = varMatch[1];
          let val;
          if (name === "$") val = process.pid;
          else if (name === "?") val = "0"; // Cannot determine actual exit code without execution context
          else if (name === "#") val = "0";
          else if (name === "!") val = "";
          else val = mark(env[name] ?? "", inDoubleQuotes);
          result += val;
          i += 1 + name.length;
        } else {
          result += ch;
          i++;
        }
      }
    } else {
      result += ch;
      i++;
    }
  }
  return result;
}

const PARAM_FLAGS = ["--param", "-p", "--annotation", "-a"];

/**
 * `ops action update --param NAME VALUE` puts VALUE between double quotes without
 * escaping it, unless it is valid JSON, which it inserts as it is. So a string is
 * passed as JSON. Objects, numbers and booleans keep their type, but a number that
 * would be written in another way (1.10, 1e5, more than 15 digits) stays a string.
 */
function paramValue(value) {
  let json;
  try {
    json = JSON.parse(value);
  } catch {
    return JSON.stringify(value);
  }
  const exact = typeof json === "number" ? String(json) === value : typeof json !== "string";
  return exact ? value : JSON.stringify(value);
}

/**
 * Split a command line into arguments as a shell does: first the words and the
 * quotes, then the values. Parsing the expanded text instead would read `$`,
 * quotes and `#` inside a secret as syntax and pass it on truncated.
 * @param cmd the command line
 * @param parse the `parse` function of shell-quote
 * @param env where the variables come from
 * @returns {string[]}
 */
export function commandArgs(cmd, parse, env = process.env) {
  const values = [];
  const placeholder = (value) => `\uE000${values.push(value) - 1}\uE001`;
  const marked = expandEnv(cmd, env, (value, quoted) =>
    quoted
      ? placeholder(value)
      // Outside quotes a value is split at blanks, and an empty one vanishes
      : value.replace(/\S+/g, placeholder)
  );
  const words = parse(marked).filter((arg) => typeof arg === "string");
  const args = words.map((arg) => arg.replace(/\uE000(\d+)\uE001/g, (_, index) => values[index]));
  for (let i = 0; i + 2 < args.length; i++) {
    if (PARAM_FLAGS.includes(args[i])) {
      i += 2;
      // A value written in the source is left to its author
      if (args[i] !== words[i]) args[i] = paramValue(args[i]);
    }
  }
  return args;
}
