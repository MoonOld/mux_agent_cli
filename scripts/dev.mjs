import { spawn } from "node:child_process";
import path from "node:path";

const children = new Set();
let stopping = false;
const usesProcessGroups = process.platform !== "win32";

function start(command, args, options = {}) {
  const child = spawn(command, args, {
    cwd: options.cwd ?? process.cwd(),
    env: options.env ?? process.env,
    stdio: "inherit",
    detached: usesProcessGroups,
  });

  children.add(child);
  child.once("exit", (code, signal) => {
    children.delete(child);
    if (stopping) return;

    stopping = true;
    for (const runningChild of children) {
      terminate(runningChild, "SIGTERM");
    }

    if (signal) {
      console.error(`${command} stopped by ${signal}`);
      process.exitCode = 1;
      return;
    }
    process.exitCode = code ?? 1;
  });

  return child;
}

function stop(signal) {
  if (stopping) return;
  stopping = true;
  for (const child of children) {
    terminate(child, signal);
  }
}

function terminate(child, signal) {
  if (!child.pid) return;
  try {
    if (usesProcessGroups) {
      process.kill(-child.pid, signal);
    } else {
      child.kill(signal);
    }
  } catch (error) {
    if (error?.code !== "ESRCH") throw error;
  }
}

process.once("SIGINT", () => stop("SIGINT"));
process.once("SIGTERM", () => stop("SIGTERM"));

const projectRoot = process.cwd();
const backendEnvironment = {
  ...process.env,
  MUX_AGENT_ALLOWED_ROOTS:
    process.env.MUX_AGENT_ALLOWED_ROOTS ?? path.dirname(projectRoot),
};

start("go", ["run", "./cmd/mux-agent"], {
  cwd: path.join(projectRoot, "backend"),
  env: backendEnvironment,
});
start(
  path.join(projectRoot, "node_modules", ".bin", "vite"),
  ["--host", "127.0.0.1"],
  { cwd: projectRoot },
);
