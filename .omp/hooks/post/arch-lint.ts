import { join } from "node:path";
import type { ExtensionAPI } from "@oh-my-pi/pi-coding-agent";

export default function (pi: ExtensionAPI) {
  pi.on("session_stop", async (event, ctx) => {
    if (event.stop_hook_active) return;

    const rootResult = await pi.exec("git", ["rev-parse", "--show-toplevel"], {
      cwd: ctx.cwd,
      timeout: 10_000,
      signal: event.signal,
    });
    if (rootResult.code !== 0) {
      return {
        decision: "block" as const,
        reason: "Could not determine the repository root for architecture lint.",
        additionalContext: rootResult.stderr || rootResult.stdout,
      };
    }

    const root = rootResult.stdout.trim();
    const result = await pi.exec("bash", [join(root, "hooks/arch-lint.sh")], {
      cwd: root,
      timeout: 300_000,
      signal: event.signal,
    });
    if (result.code === 0) return;

    return {
      decision: "block" as const,
      reason: "Architecture lint failed. Fix the reported Go dependency violations.",
      additionalContext: result.stderr || result.stdout || `arch-lint exited with code ${result.code}`,
    };
  });
}
