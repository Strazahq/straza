import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Tag } from "@/components/chip";
import { PATH_WRAP, PathText } from "@/components/path-text";

describe("PathText", () => {
  it.each(["POST /v1beta1/apps/{package}/anrRateMetricSet:query", "GET /v1", "no slash at all"])("stays one element in a tag, whose children stand in a row: %s", (request) => {
    render(<Tag className={PATH_WRAP} data-testid="tag"><PathText>{request}</PathText></Tag>);

    const tag = screen.getByTestId("tag");
    expect(tag.textContent).toBe(request);
    expect(tag.childNodes).toHaveLength(1);
    expect(tag.querySelectorAll("wbr")).toHaveLength(request.split("/").length - 1);
  });
});
