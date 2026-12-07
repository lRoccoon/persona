// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { defaultManager } from "../../lib/manager-choice";
import * as feed from "../../lib/feed";
import type { Todo } from "../../lib/todos";
import { GoalReturn } from "./TaskGoal";

afterEach(() => { vi.restoreAllMocks(); document.body.innerHTML = ""; });

it("returns goal-level feedback to the captured task round rather than writing a criterion", async () => {
 const send=vi.spyOn(feed,"sendRouted").mockResolvedValue(true);
 const todo:Todo={id:"goal-task",title:"Read report",created_at:"",updated_at:"",origin:"main",goal_review:{text:"Read and confirm the report"},supervision:{supervisor:"main",state:"user_check",done_when:[]},ask:{asked_at:"old-round",verdict:"Check report"}};
 const host=document.createElement("div");document.body.append(host);const root=createRoot(host);
 await act(async()=>root.render(<GoalReturn todo={todo}/>));
 await act(async()=>host.querySelector("button")!.click());
 await act(async()=>root.render(<GoalReturn todo={{...todo,ask:{...todo.ask!,asked_at:"new-round"}}}/>));
 const input=document.querySelector("textarea")!;
 await act(async()=>{Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype,"value")!.set!.call(input,"Add sources");input.dispatchEvent(new Event("input",{bubbles:true}));});
 const dialog=document.querySelector('[role="dialog"]')!;
 const submit=[...dialog.querySelectorAll("button")].find(b=>b.textContent==="打回")!;
 await act(async()=>submit.click());
 expect(send).toHaveBeenCalledExactlyOnceWith("main",expect.stringContaining("Add sources"),{todoId:"goal-task",askedAt:"old-round",manager:defaultManager(),verification:true});
 await act(async()=>root.unmount());
});

it("uses ordinary task feedback when no acceptance round is available", async () => {
 const send=vi.spyOn(feed,"sendRouted").mockResolvedValue(true);
 const todo:Todo={id:"legacy-task",title:"Read report",created_at:"",updated_at:"",origin:"main",supervision:{supervisor:"main",state:"user_check",done_when:[]}};
 const host=document.createElement("div");document.body.append(host);const root=createRoot(host);
 await act(async()=>root.render(<GoalReturn todo={todo}/>));
 await act(async()=>host.querySelector("button")!.click());
 const input=document.querySelector("textarea")!;
 await act(async()=>{Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype,"value")!.set!.call(input,"Fix the report");input.dispatchEvent(new Event("input",{bubbles:true}));});
 const dialog=document.querySelector('[role="dialog"]')!;
 const submit=[...dialog.querySelectorAll("button")].find(b=>b.textContent==="打回")!;
 await act(async()=>submit.click());
 expect(send).toHaveBeenCalledExactlyOnceWith("main",expect.stringContaining("Fix the report"),{todoId:"legacy-task",askedAt:"",manager:defaultManager(),verification:false});
 await act(async()=>root.unmount());
});
