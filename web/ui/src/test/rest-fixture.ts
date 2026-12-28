import type { ImportTool, OpenAPIImport, RestToolDoc } from "@/lib/rest-model";

// The answers of POST /v1/admin/apps/import/openapi that the REST API
// server's suites read: a small API of invoices in the shape
// internal/server/api_apps_openapi.go answers, and a list of any length.

// importTool is one tool of an answer, with the access a method gets from
// the reader when none is given.
export function importTool(method: string, path: string, name: string, description: string, more: Partial<RestToolDoc> & { tags?: string[]; notes?: string[] } = {}): ImportTool {
  const { tags = [], notes = [], ...rest } = more;
  const access = method === "GET" ? "read" : method === "DELETE" ? "destructive" : "write";
  return { tool: { name, access, description, request: { method, path }, ...rest }, tags, notes };
}

export const INVOICES: OpenAPIImport = {
  name: "invoices",
  title: "Invoicely API",
  version: "2.4.0",
  base_url: "https://api.invoicely.example/v2",
  servers: ["https://api.invoicely.example/v2"],
  credential: { kind: "static", inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } },
  credential_note: "",
  tools: [
    importTool("GET", "/invoices", "invoices_list", "Lists the invoices of one customer, newest first.", {
      params: { customerId: { in: "query", type: "string", description: "The customer whose invoices to list." } },
      responseHeaders: ["Link"],
      tags: ["Invoices"],
    }),
    importTool("POST", "/invoices/search", "invoices_search", "Finds invoices by number, amount or customer name.", {
      request: { method: "POST", path: "/invoices/search", encoding: "json" },
      body: { type: "object", properties: { query: { type: "string" } }, required: ["query"] },
      tags: ["Invoices"],
    }),
    importTool("PATCH", "/invoices/{invoiceId}", "invoice_update", "Changes the due date, memo or lines of one draft invoice.", {
      params: { invoiceId: { in: "path", type: "string", required: true } },
      tags: ["Invoices"],
    }),
    importTool("POST", "/invoices/{invoiceId}/remind", "invoice_remind_a1b2c3", "Sends a payment reminder for one overdue invoice.", {
      tags: ["Invoices"],
      notes: ["name-shortened"],
    }),
    importTool("DELETE", "/customers/{customerId}", "customer_delete", "Deletes one customer that has no open invoices.", {
      maxResponseBytes: 4096,
      tags: ["Customers"],
    }),
  ],
  left_out: [
    { method: "POST", path: "/invoices/{invoiceId}/attachments", reason: "It takes an XML body.", tags: ["Invoices"] },
    { method: "", path: "/reports/export", reason: "Its entry in the file is not an operation.", tags: [] },
  ],
  incomplete: false,
};

// manyTools answers n tools on n paths, each with one parameter, as large a
// list as GitHub's file.
export function manyTools(n: number): ImportTool[] {
  return Array.from({ length: n }, (_, i) =>
    importTool("GET", "/things/" + i + "/{part}", "thing_" + i, "Reads thing number " + i + ".", {
      params: { part: { in: "path", type: "string", required: true } },
      tags: ["Tag" + (i % 40)],
    }),
  );
}
