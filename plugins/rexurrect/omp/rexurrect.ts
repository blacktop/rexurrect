import { writeFile } from "node:fs/promises";
import type { ExtensionAPI } from "@oh-my-pi/pi-coding-agent";

type Ctx = {
	mode?: string;
	agent?: { kind: string };
	sessionManager: { getSessionId(): string; isSessionOnDisk?(): boolean };
};

// rexurrect-launch grants ownership through RR_HOST and its own pid in RR_LAUNCHER_PID,
// and listens on RR_PIPE. Only the process the launcher started is the owner: a nested omp
// inherits the markers but has another parent. Read once at load, because child sessions
// reuse this module.
const { RR_HOST, RR_LAUNCHER_PID, RR_PIPE } = process.env;
const pipe = RR_HOST === "omp" && process.ppid === Number(RR_LAUNCHER_PID) ? RR_PIPE : undefined;

export default function (pi: ExtensionAPI) {
	let reported: string | undefined;

	const report = async (_event: unknown, ctx: Ctx) => {
		// Only the interactive main session owns the pane: print-mode children and subagents must not.
		if (!pipe || ctx.mode !== "tui" || ctx.agent?.kind !== "main") return;
		// A session that is not on disk yet has nothing to resume.
		const id = ctx.sessionManager.getSessionId();
		if (!id || id === reported || !ctx.sessionManager.isSessionOnDisk?.()) return;
		reported = id;
		try {
			// Opened for reading too, so a launcher that is gone cannot block omp.
			await writeFile(pipe, `${id}\n`, { flag: "r+" });
		} catch {
			// Never let this disturb the session; the next event tries again.
			reported = undefined;
		}
	};

	pi.on("session_start", report);
	pi.on("session_switch", report);
	pi.on("session_branch", report);
	pi.on("turn_end", report);
	pi.on("agent_end", report);
}
