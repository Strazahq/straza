import type { RestToolDoc } from "@/lib/rest-model";

// The three tools that take a file to App Store Connect, as a document
// holds them: one reserves the upload, one sends the file to the address
// the first one answered, and one says that the upload is done.
export const RESERVE: RestToolDoc = {
  name: "asset_image_reserve", access: "write", description: "Reserves the upload of one picture.", request: { method: "POST", path: "/v1/appAssetLibraryImages", encoding: "json" },
  body: { type: "object", properties: { fileName: { type: "string" }, fileSize: { type: "integer" } } },
};
export const PLACE = "data.attributes.uploadOperations[].url";
export const UPLOAD: RestToolDoc = {
  name: "upload_send", access: "write", description: "Sends the file to the address a reserve tool answered.",
  request: { method: "PUT", encoding: "raw", address: { hosts: ["*.blobstore.apple.com"], from: { asset_image_reserve: PLACE } } },
  params: { blobType: { in: "header", name: "x-ms-blob-type", type: "string", fixed: "BlockBlob" } },
  body: { type: "string", description: "The file.", "x-straza-file": { types: ["image/png", "application/pdf"], maxBytes: 20_000_000 } },
  futureMember: { kept: true },
};
export const FINISH: RestToolDoc = { name: "asset_image_finish", access: "write", description: "Says that the upload is done.", request: { method: "PATCH", path: "/v1/appAssetLibraryImages/{id}", encoding: "json" } };
export const UPLOAD_KEY = "PUT an address at *.blobstore.apple.com";
