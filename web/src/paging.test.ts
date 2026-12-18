import { describe, expect, it } from "vitest";
import { emptyList, pagedReducer, type Paged, type PagedAction } from "./paging";

type List = Paged<string, number>;
const play = (from: List, ...actions: PagedAction<string, number>[]) => actions.reduce(pagedReducer<string, number>, from);

const firstPage = play(emptyList, { type: "open" }, { type: "opened", page: { items: ["c", "b"], next: 2 } });

describe("pagedReducer", () => {
  it("is loading until the first page comes", () => {
    expect(emptyList.status).toBe("loading");
    expect(firstPage).toEqual({ status: "ready", items: ["c", "b"], next: 2, more: "idle" });
  });
  it("fails when the first page does not come, and can be opened again", () => {
    const failed = play(emptyList, { type: "opened", page: null });
    expect(failed).toMatchObject({ status: "failed", items: [] });
    expect(play(failed, { type: "open" }).status).toBe("loading");
  });
  it("adds the next page after what is shown, until there is none left", () => {
    const asking = play(firstPage, { type: "more" });
    expect(asking).toMatchObject({ items: ["c", "b"], more: "loading" });
    expect(play(asking, { type: "added", after: 2, page: { items: ["a"] } })).toEqual({ status: "ready", items: ["c", "b", "a"], next: undefined, more: "idle" });
  });
  it("keeps what is shown when the next page does not come, and can ask again", () => {
    const failed = play(firstPage, { type: "more" }, { type: "added", after: 2, page: null });
    expect(failed).toEqual({ ...firstPage, more: "failed" });
    expect(play(failed, { type: "more" }, { type: "added", after: 2, page: { items: ["a"] } }).items).toEqual(["c", "b", "a"]);
  });
  it("drops a late page of a list that was opened again meanwhile", () => {
    const reopened = play(firstPage, { type: "more" }, { type: "open" }, { type: "opened", page: { items: ["d", "c"], next: 3 } });
    expect(play(reopened, { type: "added", after: 2, page: { items: ["a"] } })).toBe(reopened);
  });
});
