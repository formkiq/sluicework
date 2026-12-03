#!/bin/sh
set -eu
node -e 'const fs=require("node:fs"); const ids=["dockerfile-success","image-success","dockerfile-failure"];const id=process.env.INPUT_MESSAGE;if(!ids.includes(id))process.exit(1);fs.appendFileSync(process.env.GITHUB_WORKSPACE+"/smoke-action-post.jsonl",JSON.stringify({id,post:true})+"\n");'
printf 'Synthetic smoke post completed\n'
