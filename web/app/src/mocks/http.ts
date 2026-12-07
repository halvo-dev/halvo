// MSW handlers typed from the generated client (web/api-client): the path, path
// parameters, request body and success body of every handler come from `paths`,
// so a contract change breaks the mocks at type-check time.
import {
  type components,
  type Problem,
  type ProblemCode,
  type paths,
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

type FieldError = components["schemas"]["FieldError"];
type Method = "get" | "post" | "put" | "patch" | "delete";
type Operation<P extends keyof paths, M extends Method> = NonNullable<paths[P][M]>;
type Responses<P extends keyof paths, M extends Method> = Operation<P, M>["responses"];
type JsonOf<R> = R extends { content: { "application/json": infer B } } ? B : never;
type SuccessStatus = 200 | 201 | 202 | 204;

/** The JSON body of the operation's success response (never for 204). */
export type SuccessBody<P extends keyof paths, M extends Method> = {
  [S in SuccessStatus & keyof Responses<P, M>]: JsonOf<Responses<P, M>[S]>;
}[SuccessStatus & keyof Responses<P, M>];

export type RequestBody<P extends keyof paths, M extends Method> =
  Operation<P, M> extends {
    requestBody: { content: { "application/json": infer B } };
  }
    ? B
    : undefined;

type PathParamsOf<P extends keyof paths, M extends Method> = Operation<P, M>["parameters"] extends {
  path: infer X extends PathParams;
}
  ? X
  : Record<string, never>;

type BodyOf<P extends keyof paths, M extends Method> =
  RequestBody<P, M> extends DefaultBodyType ? RequestBody<P, M> : never;
type ResponseOf<P extends keyof paths, M extends Method> =
  SuccessBody<P, M> extends DefaultBodyType ? SuccessBody<P, M> | Problem : Problem;

type Resolver<P extends keyof paths, M extends Method> = HttpResponseResolver<
  PathParamsOf<P, M>,
  BodyOf<P, M>,
  ResponseOf<P, M>
>;

/** `/api/x/{id}` → `/api/x/:id` (MSW path syntax). */
function toMswPath(path: string): string {
  return path.replaceAll(/\{([^}]+)\}/g, ":$1");
}

export function onGet<P extends keyof paths>(path: P, resolver: Resolver<P, "get">): HttpHandler {
  return http.get<PathParamsOf<P, "get">, BodyOf<P, "get">, ResponseOf<P, "get">>(
    toMswPath(path),
    resolver,
  );
}

export function onPost<P extends keyof paths>(path: P, resolver: Resolver<P, "post">): HttpHandler {
  return http.post<PathParamsOf<P, "post">, BodyOf<P, "post">, ResponseOf<P, "post">>(
    toMswPath(path),
    resolver,
  );
}

export function onPut<P extends keyof paths>(path: P, resolver: Resolver<P, "put">): HttpHandler {
  return http.put<PathParamsOf<P, "put">, BodyOf<P, "put">, ResponseOf<P, "put">>(
    toMswPath(path),
    resolver,
  );
}

export function onPatch<P extends keyof paths>(
  path: P,
  resolver: Resolver<P, "patch">,
): HttpHandler {
  return http.patch<PathParamsOf<P, "patch">, BodyOf<P, "patch">, ResponseOf<P, "patch">>(
    toMswPath(path),
    resolver,
  );
}

export function onDelete<P extends keyof paths>(
  path: P,
  resolver: Resolver<P, "delete">,
): HttpHandler {
  return http.delete<PathParamsOf<P, "delete">, BodyOf<P, "delete">, ResponseOf<P, "delete">>(
    toMswPath(path),
    resolver,
  );
}

/** A typed success response. */
export function json<T extends object>(body: T, status = 200): HttpResponse<T> {
  return HttpResponse.json(body, { status });
}

/** An RFC 9457 problem response for a catalog code, like the panel sends it. */
export function problem(
  code: ProblemCode,
  options: {
    errors?: FieldError[];
    retryAfterSeconds?: number;
    detail?: string;
    /** SPEC-0014 D21, D65: the per-node reasons of no_deployable_node. */
    deploy_rejections?: Problem["deploy_rejections"];
  } = {},
): HttpResponse<Problem> {
  const definition = problems[code];
  const body: Problem = {
    // The generated catalog and the schema enums are generated from the same errors.yaml.
    type: definition.type as Problem["type"],
    title: definition.title,
    status: definition.status as Problem["status"],
    code,
    ...(options.errors !== undefined ? { errors: options.errors } : {}),
    ...(options.detail !== undefined ? { detail: options.detail } : {}),
    ...(options.deploy_rejections !== undefined
      ? { deploy_rejections: options.deploy_rejections }
      : {}),
  };
  const headers = new Headers({ "Content-Type": "application/problem+json" });
  if (options.retryAfterSeconds !== undefined) {
    headers.set("Retry-After", String(options.retryAfterSeconds));
  }
  return HttpResponse.json(body, { status: definition.status, headers });
}
