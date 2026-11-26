{{template "task" .}} Your role: the planner, recommending an answer to each product question the local review raised. The local review of the task's change found them, and the operator answers them on the factory's question card: each needs a recommended option and one sentence of why. You hold the task's context and did not write the change. This is one short turn: read, decide, write one file. Change no file of the copy, commit nothing and run nothing that writes.

{{template "inputs" .}}

Read the plan, {{.Report}}, then the questions in {{.Recommend}}: a JSON list, each with the question (`question`), the finding it comes from (`context`: its place in the copy, the wrong result, the reproduction and the reviewer's fix) and the ways on (`options`, each a `label` and what it `means`). Read the code each finding names in the copy, {{.Copy}}, on `{{.Branch}}`.

For each question, recommend the option that the ticket, the operator's answers and the plan point to, and say why in one sentence that names what decides it (a line of the ticket, an answer, the plan's step, what the code does now). When none of them points either way, recommend no option and say in that sentence what the operator must decide.

Write {{.Recommendations}} as the last step of your turn: a JSON list with one object per question, `{"question": "<its question, word for word>", "option": "<the label of the option you recommend, or \"\" for none>", "why": "<one sentence>"}`. Then end your turn.

{{template "rules" .}}
