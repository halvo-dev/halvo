// A `fetch`-shaped transport over XMLHttpRequest, used only as the `fetch`
// option of the generated daemon client for uploads: `fetch` reports no upload
// progress, XHR does (§ 7.4). The request (URL, method, headers, body) is the
// one the generated client built; nothing is added or logged.

export type UploadProgress = (loaded: number, total: number) => void;

function parseHeaders(raw: string): Headers {
  const headers = new Headers();
  for (const line of raw.trim().split(/[\r\n]+/)) {
    const index = line.indexOf(":");
    if (index <= 0) continue;
    headers.append(line.slice(0, index).trim(), line.slice(index + 1).trim());
  }
  return headers;
}

export function xhrFetch(onProgress: UploadProgress): (request: Request) => Promise<Response> {
  return async (request) => {
    const body =
      request.method === "GET" || request.method === "HEAD" ? null : await request.blob();
    return new Promise<Response>((resolve, reject) => {
      const xhr = new XMLHttpRequest();
      const abort = () => xhr.abort();
      if (request.signal.aborted) {
        reject(new DOMException("The upload was canceled.", "AbortError"));
        return;
      }
      request.signal.addEventListener("abort", abort, { once: true });
      xhr.open(request.method, request.url);
      xhr.withCredentials = false;
      xhr.responseType = "arraybuffer";
      request.headers.forEach((value, key) => {
        xhr.setRequestHeader(key, value);
      });
      xhr.upload.addEventListener("progress", (event) => {
        onProgress(event.loaded, event.lengthComputable ? event.total : (body?.size ?? 0));
      });
      xhr.addEventListener("load", () => {
        request.signal.removeEventListener("abort", abort);
        const status = xhr.status;
        const empty = status === 204 || status === 304;
        resolve(
          new Response(empty ? null : (xhr.response as ArrayBuffer | null), {
            status,
            statusText: xhr.statusText,
            headers: parseHeaders(xhr.getAllResponseHeaders()),
          }),
        );
      });
      xhr.addEventListener("error", () => {
        request.signal.removeEventListener("abort", abort);
        reject(new TypeError("The upload failed."));
      });
      xhr.addEventListener("abort", () => {
        reject(new DOMException("The upload was canceled.", "AbortError"));
      });
      xhr.send(body);
    });
  };
}
