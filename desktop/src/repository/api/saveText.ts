import { isApiError } from "../../api/client";

export type TextSnapshot = { value: string; revision: number };

/** Retry a document-wide revision conflict only while the edited text is unchanged. */
export async function saveText<T>(
  original: TextSnapshot,
  save: (revision: number) => Promise<T>,
  read: () => Promise<TextSnapshot>,
): Promise<T> {
  try {
    return await save(original.revision);
  } catch (error) {
    if (!isApiError(error, "conflict")) throw error;
    const latest = await read();
    if (latest.value !== original.value || latest.revision === original.revision) throw error;
    return save(latest.revision);
  }
}
