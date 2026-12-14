/** A short user-facing message for any thrown value. */
export function message(error: unknown): string {
  if (error && typeof error === "object") {
    const reqId = (error as { requestId?: unknown }).requestId;
    const suffix = typeof reqId === "string" && reqId ? ` (ref: ${reqId})` : "";
    const response = (error as { response?: { message?: unknown } }).response;
    if (typeof response?.message === "string" && response.message)
      return response.message + suffix;
    if (error instanceof Error && error.message) return error.message + suffix;
  }
  return "Something went wrong. Please retry.";
}
