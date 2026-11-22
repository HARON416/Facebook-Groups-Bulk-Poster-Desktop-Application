import { Call } from '@wailsio/runtime';
import type { PostingLogsPage } from '../../bindings/postika';

// IDs are registered in posting_logs.go, including for obfuscated builds.
export function getFilteredPostingLogs(profile: string, page: number, pageSize: number, filter: string, query: string): Promise<PostingLogsPage> {
  return Call.ByID(4192867160, profile, page, pageSize, filter, query);
}

export function copyPostingDebugDetails(profile: string, runId: number, logId: number): Promise<void> {
  return Call.ByID(3582277494, profile, runId, logId);
}
