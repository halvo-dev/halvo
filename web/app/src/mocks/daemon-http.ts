// MSW handlers for the daemon File API, typed from the generated daemon schema
// (web/api-client/src/daemon-schema.ts) like http.ts does for the panel. The
// File API lives on the node's origin, so every handler matches any origin.
import {
  type DaemonProblem,
  type daemonComponents,
  type daemonPaths,
  type ProblemCode,
  problems,
} from "@halvo/api-client";
import {
  type DefaultBodyType,
  type HttpHandler,
  HttpResponse,
  type HttpResponseResolver,
  http,
  type PathParams,
} from "msw";

type FieldError = daemonComponents["schemas"]["FieldError"];
type Method = "get" | "post" | "put";
type Operation<P extends keyof daemonPaths, M extends Method> = NonNullable<daemonPaths[P][M]>;
type Responses<P extends keyof daemonPaths, M extends Method> = Operation<P, M>["responses"];
type JsonOf<R> = R extends { content: { "application/json": infer B } } ? B : never;
type SuccessStatus = 200 | 201 | 202;

export type DaemonSuccessBody<P extends keyof daemonPaths, M extends Method> = {
  [S in SuccessStatus & keyof Responses<P, M>]: JsonOf<Responses<P, M>[S]>;
}[SuccessStatus & keyof Responses<P, M>];

type RequestJson<P extends keyof daemonPaths, M extends Method> =
  Operation<P, M> extends { requestBody: { content: { "application/json": infer B } } }
    ? B
    : DefaultBodyType;

type PathParamsOf<P extends keyof daemonPaths, M extends Method> = Operation<
  P,
  M
>["parameters"] extends { path: infer X extends PathParams }
  ? X
  : Record<string, never>;

type BodyOf<P extends keyof daemonPaths, M extends Method> =
  RequestJson<P, M> extends DefaultBodyType ? RequestJson<P, M> : never;
type ResponseOf<P extends keyof daemonPaths, M extends Method> =
  DaemonSuccessBody<P, M> extends DefaultBodyType
    ? DaemonSuccessBody<P, M> | DaemonProblem | ArrayBuffer | string
    : DaemonProblem | ArrayBuffer | string;

type Resolver<P extends keyof daemonPaths, M extends Method> = HttpResponseResolver<
  PathParamsOf<P, M>,
  BodyOf<P, M>,
  ResponseOf<P, M>
>;

/** The daemon's CORS answer (D17, § 3): the requesting origin, never credentials. */
function withCors(request: Request, response: Response): Response {
  response.headers.set("Access-Control-Allow-Origin", request.headers.get("Origin") ?? "*");
  response.headers.set("Vary", "Origin");
  response.headers.set(
    "Access-Control-Expose-Headers",
    "Content-Length, Last-Modified, ETag, X-Halvo-File-Mode",
  );
  return response;
}

function cors<P extends PathParams, B extends DefaultBodyType, R extends DefaultBodyType>(
  resolver: HttpResponseResolver<P, B, R>,
): HttpResponseResolver<P, B, R> {
  return async (info) => {
    const result = await resolver(info);
    return result instanceof Response ? (withCors(info.request, result) as typeof result) : result;
  };
}

/** CORS preflights of the File API, as the daemon answers them for the panel origin. */
export function daemonPreflight(): HttpHandler {
  return http.options("*/api/servers/:server_id/fs/*", ({ request }) =>
    withCors(
      request,
      new HttpResponse(null, {
        status: 204,
        headers: {
          "Access-Control-Allow-Methods": "GET, POST, PUT",
          "Access-Control-Allow-Headers": "Authorization, Content-Type, If-Match",
          "Access-Control-Max-Age": "600",
        },
      }),
    ),
  );
}

/** `/api/x/{id}` → `*\/api/x/:id`: any node origin. */
function toMswPath(path: string): string {
  return `*${path.replaceAll(/\{([^}]+)\}/g, ":$1")}`;
}

export function onDaemonGet<P extends keyof daemonPaths>(
  path: P,
  resolver: Resolver<P, "get">,
): HttpHandler {
  return http.get<PathParamsOf<P, "get">, BodyOf<P, "get">, ResponseOf<P, "get">>(
    toMswPath(path),
    cors(resolver),
  );
}

export function onDaemonPost<P extends keyof daemonPaths>(
  path: P,
  resolver: Resolver<P, "post">,
): HttpHandler {
  return http.post<PathParamsOf<P, "post">, BodyOf<P, "post">, ResponseOf<P, "post">>(
    toMswPath(path),
    cors(resolver),
  );
}

export function onDaemonPut<P extends keyof daemonPaths>(
  path: P,
  resolver: Resolver<P, "put">,
): HttpHandler {
  return http.put<PathParamsOf<P, "put">, BodyOf<P, "put">, ResponseOf<P, "put">>(
    toMswPath(path),
    cors(resolver),
  );
}

/** An RFC 9457 problem response of the File API for a catalog code. */
export function daemonProblem(
  code: ProblemCode,
  options: { errors?: FieldError[]; retryAfterSeconds?: number } = {},
): HttpResponse<DaemonProblem> {
  const definition = problems[code];
  const body: DaemonProblem = {
    type: definition.type as DaemonProblem["type"],
    title: definition.title,
    status: definition.status as DaemonProblem["status"],
    code,
    ...(options.errors !== undefined ? { errors: options.errors } : {}),
  };
  const headers = new Headers({
    "Content-Type": "application/problem+json",
    "Cache-Control": "no-store",
  });
  if (options.retryAfterSeconds !== undefined) {
    headers.set("Retry-After", String(options.retryAfterSeconds));
  }
  return HttpResponse.json(body, { status: definition.status, headers });
}

/** The bearer token of a File API request (tests assert on it; it is a fake value). */
export function bearerOf(request: Request): string | undefined {
  const header = request.headers.get("Authorization");
  return header?.startsWith("Bearer ") === true ? header.slice("Bearer ".length) : undefined;
}
