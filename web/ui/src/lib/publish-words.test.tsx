import { describe, expect, it } from "vitest";
import { haveRoles, kindCount, newAddresses, noMatch, openLine, publishServer, publishTitle, shortType, typeAddress } from "./publish-words";

// The words of the publish dialog that change with a number or a name.

describe("the words of the publish dialog", () => {
  it.each<[string[], string]>([
    [[], ""],
    [["2 addresses", "files", "Client id"], "2 addresses, files and Client id are open"],
    [["1 address"], "1 address is open"],
    [["2 addresses"], "2 addresses are open"],
    [["12 roles"], "12 roles are open"],
    [["1,200 roles"], "1,200 roles are open"],
    [["files"], "Files are open"],
    [["Client id"], "Client id is open"],
    [["Private key of desk", "Private key of shelf"], "Private key of desk and Private key of shelf are open"],
  ])("says what is open of %j", (parts, want) => {
    expect(openLine(parts)).toBe(want);
  });

  it.each<[number, number, string]>([
    [0, 1, "nobody has the role yet"],
    [0, 2, "nobody has the roles yet"],
    [1, 1, "1 person has the role"],
    [3, 2, "3 people have the roles"],
    [1200, 2, "1,200 people have the roles"],
  ])("says who holds what for %i on %i roles", (people, roles, want) => {
    expect(haveRoles(people, roles)).toBe(want);
  });

  it("titles the dialog and its parts", () => {
    expect([publishServer("desk"), publishTitle("41")]).toEqual(["Publish desk", "Publish draft 41"]);
    expect([kindCount("App", 1), kindCount("Role", 2), kindCount("PolicySet", 1), kindCount("PolicySet", 2)]).toEqual(["1 MCP server", "2 roles", "1 policy", "2 policies"]);
    expect([newAddresses(1), newAddresses(2)]).toEqual(["New address", "New addresses"]);
    expect([typeAddress("api.example.com"), noMatch("Client id")]).toEqual(["Type the address api.example.com", "The key and the Client id do not match"]);
  });

  it.each([["image/png", "PNG"], ["image/jpeg", "JPEG"], ["application/pdf", "PDF"], ["application/zip", "ZIP"], ["text/csv", "text/csv"], ["toString", "toString"]])("says the type %s as %s", (type, want) => {
    expect(shortType(type)).toBe(want);
  });
});
