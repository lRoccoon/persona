Withdraw pending work from a task_plan this conversation proposed when the work was done elsewhere or the user dropped it. On a partially started plan, this skips only tasks still waiting for permissions. Started tasks and their to-dos stay intact. Other conversations' plans and plans with no pending work are refused. Give a one-sentence reason for the record and tell the user what you withdrew and why.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["plan_id", "reason"],
  "properties": {
    "plan_id": {
      "type": "string",
      "description": "the plan's id (plan_…), as task_plan's answer or the snapshot's plans waiting to start give it"
    },
    "reason": {
      "type": "string",
      "description": "why it is no longer needed, in the user's language, one sentence"
    }
  }
}
```
