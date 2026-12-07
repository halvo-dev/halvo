// The webhook operations of both scopes (SPEC-0008 § Contract delta): global
// webhooks under /api/application/webhooks (`admin.webhooks.manage`), server
// webhooks under /api/client/servers/{server_id}/webhooks (`server.webhooks.*`).
// Responses with a secret (create, rotate) are returned to the caller only and
// never written to the query cache (S-13).
import type {
  Webhook,
  WebhookCreate,
  WebhookCreated,
  WebhookDelivery,
  WebhookScope,
  WebhookTestResult,
  WebhookUpdate,
} from "@/features/webhooks/webhook-model";
import { WEBHOOK_LIMITS } from "@/features/webhooks/webhook-model";
import { api, type Schemas, unwrap } from "@/lib/api";

type WebhookList = Schemas["WebhookList"];
type DeliveryList = Schemas["WebhookDeliveryList"];

const page = (cursor: string | undefined, limit: number) => ({
  limit,
  ...(cursor !== undefined ? { cursor } : {}),
});

export function listWebhooks(scope: WebhookScope, cursor?: string): Promise<WebhookList> {
  const query = page(cursor, 100);
  return scope.kind === "global"
    ? unwrap(api.GET("/api/application/webhooks", { params: { query } }))
    : unwrap(
        api.GET("/api/client/servers/{server_id}/webhooks", {
          params: { path: { server_id: scope.serverId }, query },
        }),
      );
}

export function getWebhook(scope: WebhookScope, id: string): Promise<Webhook> {
  return scope.kind === "global"
    ? unwrap(
        api.GET("/api/application/webhooks/{webhook_id}", {
          params: { path: { webhook_id: id } },
        }),
      )
    : unwrap(
        api.GET("/api/client/servers/{server_id}/webhooks/{webhook_id}", {
          params: { path: { server_id: scope.serverId, webhook_id: id } },
        }),
      );
}

export function createWebhook(scope: WebhookScope, body: WebhookCreate): Promise<WebhookCreated> {
  return scope.kind === "global"
    ? unwrap(api.POST("/api/application/webhooks", { body }))
    : unwrap(
        api.POST("/api/client/servers/{server_id}/webhooks", {
          params: { path: { server_id: scope.serverId } },
          body,
        }),
      );
}

export function updateWebhook(
  scope: WebhookScope,
  id: string,
  body: WebhookUpdate,
): Promise<Webhook> {
  return scope.kind === "global"
    ? unwrap(
        api.PATCH("/api/application/webhooks/{webhook_id}", {
          params: { path: { webhook_id: id } },
          body,
        }),
      )
    : unwrap(
        api.PATCH("/api/client/servers/{server_id}/webhooks/{webhook_id}", {
          params: { path: { server_id: scope.serverId, webhook_id: id } },
          body,
        }),
      );
}

export async function deleteWebhook(scope: WebhookScope, id: string): Promise<void> {
  if (scope.kind === "global") {
    await unwrap(
      api.DELETE("/api/application/webhooks/{webhook_id}", {
        params: { path: { webhook_id: id } },
      }),
    );
    return;
  }
  await unwrap(
    api.DELETE("/api/client/servers/{server_id}/webhooks/{webhook_id}", {
      params: { path: { server_id: scope.serverId, webhook_id: id } },
    }),
  );
}

export function testWebhook(scope: WebhookScope, id: string): Promise<WebhookTestResult> {
  return scope.kind === "global"
    ? unwrap(
        api.POST("/api/application/webhooks/{webhook_id}/test", {
          params: { path: { webhook_id: id } },
        }),
      )
    : unwrap(
        api.POST("/api/client/servers/{server_id}/webhooks/{webhook_id}/test", {
          params: { path: { server_id: scope.serverId, webhook_id: id } },
        }),
      );
}

export function rotateWebhookSecret(scope: WebhookScope, id: string): Promise<WebhookCreated> {
  return scope.kind === "global"
    ? unwrap(
        api.POST("/api/application/webhooks/{webhook_id}/rotate-secret", {
          params: { path: { webhook_id: id } },
        }),
      )
    : unwrap(
        api.POST("/api/client/servers/{server_id}/webhooks/{webhook_id}/rotate-secret", {
          params: { path: { server_id: scope.serverId, webhook_id: id } },
        }),
      );
}

export function listDeliveries(
  scope: WebhookScope,
  id: string,
  cursor: string | undefined,
  limit: number = WEBHOOK_LIMITS.deliveriesPage,
): Promise<DeliveryList> {
  const query = page(cursor, limit);
  return scope.kind === "global"
    ? unwrap(
        api.GET("/api/application/webhooks/{webhook_id}/deliveries", {
          params: { path: { webhook_id: id }, query },
        }),
      )
    : unwrap(
        api.GET("/api/client/servers/{server_id}/webhooks/{webhook_id}/deliveries", {
          params: { path: { server_id: scope.serverId, webhook_id: id }, query },
        }),
      );
}

export function redeliverWebhook(
  scope: WebhookScope,
  webhookId: string,
  deliveryId: string,
  key: string,
): Promise<WebhookDelivery> {
  const header = { "Idempotency-Key": key };
  return scope.kind === "global"
    ? unwrap(
        api.POST("/api/application/webhooks/{webhook_id}/deliveries/{delivery_id}/redeliver", {
          params: { path: { webhook_id: webhookId, delivery_id: deliveryId }, header },
        }),
      )
    : unwrap(
        api.POST(
          "/api/client/servers/{server_id}/webhooks/{webhook_id}/deliveries/{delivery_id}/redeliver",
          {
            params: {
              path: { server_id: scope.serverId, webhook_id: webhookId, delivery_id: deliveryId },
              header,
            },
          },
        ),
      );
}
