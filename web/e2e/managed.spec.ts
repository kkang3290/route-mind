import { test, expect, type Page } from '@playwright/test'

test('real console: identity, one-time key, dual deployment publication, HTTP/SSE/embedding ledger, quota, revocation and rollback',async({page,request},testInfo)=>{
 const errors:string[]=[]
 page.on('pageerror',error=>errors.push(error.message))
 page.on('console',message=>{if(message.type()==='error'&&!message.text().includes('401'))errors.push(message.text())})
 await page.goto('/admin/')
 await page.getByLabel('管理员凭据').fill(process.env.RM_E2E_ADMIN!)
 await page.getByRole('button',{name:'登录控制台'}).click()
 await expect(page.getByRole('heading',{name:'网关概览'})).toBeVisible()
 await expect(page.locator('input[type="password"]')).toHaveCount(0)
 await expect(page.getByText('上游调用',{exact:true}).first()).toBeVisible()
 await expect(page.getByRole('status')).toHaveCount(0)
 await page.screenshot({path:testInfo.outputPath('overview.png'),fullPage:true})

 async function navigate(label:string){await page.getByRole('navigation',{name:'主要导航'}).getByRole('link',{name:label,exact:true}).click()}
 await navigate('项目');await page.getByRole('button',{name:'创建项目',exact:true}).click()
 await page.getByLabel('项目 ID',{exact:true}).fill('browser-project');await page.getByLabel('名称',{exact:true}).fill('浏览器验证项目');await page.getByLabel('租户 ID',{exact:true}).fill('default');await page.getByRole('button',{name:'保存项目',exact:true}).click()
 await expect(page.getByRole('dialog')).toHaveCount(0)
 await navigate('主体');await page.getByRole('button',{name:'创建主体',exact:true}).click()
 await page.getByLabel('主体 ID',{exact:true}).fill('browser-user');await page.getByLabel('名称',{exact:true}).fill('浏览器验证主体');await page.getByLabel('项目 ID',{exact:true}).fill('browser-project');await page.getByLabel('允许模型',{exact:true}).fill('balanced, vector');await page.getByLabel('允许 Provider',{exact:true}).fill('mock-openai');await page.getByRole('button',{name:'保存主体',exact:true}).click();await expect(page.getByRole('dialog')).toHaveCount(0)
 await navigate('API 密钥');await page.getByRole('button',{name:'创建密钥'}).click();await page.getByLabel('名称',{exact:true}).fill('浏览器验证 Key');await page.getByLabel('主体 ID',{exact:true}).fill('browser-user');await page.getByRole('button',{name:'生成密钥'}).click()
 const secret=await page.locator('.secret code').innerText();expect(secret).toMatch(/^rm_/)
 await page.getByRole('button',{name:'我已安全保存'}).click();await expect(page.locator('.secret')).toHaveCount(0)
 expect(await page.evaluate(()=>localStorage.length)).toBe(0)

 async function publish(id:number){await navigate('配置发布');await page.getByRole('button',{name:`查看 #${id}`,exact:true}).click();await page.getByRole('button',{name:'验证草稿'}).click();await expect(page.getByText('验证通过',{exact:true})).toBeVisible();await page.getByRole('button',{name:'发布版本',exact:true}).click();await page.getByRole('button',{name:'确认发布版本',exact:true}).click();await expect(page.getByRole('dialog')).toHaveCount(1);await page.getByRole('button',{name:'关闭',exact:true}).click();await expect(page.getByRole('dialog')).toHaveCount(0)}
 async function price(page:Page,index:number){await page.getByLabel(`配置价格 ${index}`,{exact:false}).check();await page.getByLabel(`价格版本 ${index}`,{exact:true}).fill('browser-demo');await page.getByLabel(`演示价格 ${index}`,{exact:true}).check();await page.getByLabel(`输入 USD micros / 百万 tokens ${index}`,{exact:true}).fill('1000000');await page.getByLabel(`输出 USD micros / 百万 tokens ${index}`,{exact:true}).fill('1000000')}
 await navigate('逻辑模型');await page.getByRole('button',{name:'新增逻辑模型',exact:true}).click();await page.getByLabel('逻辑模型 ID',{exact:true}).fill('balanced')
 await page.getByLabel('Deployment ID 1',{exact:true}).fill('browser-primary');await page.getByRole('combobox',{name:'Provider 连接 1',exact:true}).selectOption('mock-openai');await page.getByLabel('上游模型 1',{exact:true}).fill('mock-fail');await price(page,1)
 await page.getByRole('button',{name:'添加 Deployment'}).click();await page.getByLabel('Deployment ID 2',{exact:true}).fill('browser-secondary');await page.getByRole('combobox',{name:'Provider 连接 2',exact:true}).selectOption('mock-openai');await page.getByLabel('上游模型 2',{exact:true}).fill('mock-small');await page.getByLabel('优先级 2',{exact:true}).fill('1');await price(page,2)
 await page.getByRole('button',{name:'创建配置草稿',exact:true}).click();await expect(page.getByText(/草稿 #2 已创建/)).toBeVisible();await publish(2)

 const infer=async(model:string,stream=false,base=process.env.RM_E2E_BASE!)=>request.post(base+'/v1/chat/completions',{headers:{Authorization:`Bearer ${secret}`},data:{model,messages:[{role:'user',content:'local mock only'}],max_tokens:32,stream}})
 let response=await infer('balanced');expect(response.status()).toBe(200);expect((await response.json()).model).toBe('balanced')
 response=await infer('balanced',true);expect(response.status()).toBe(200);expect(await response.text()).toContain('[DONE]')
 // Same published policy is authoritative for a second real application instance.
 response=await infer('balanced',false,process.env.RM_E2E_SECOND!);expect(response.status()).toBe(200)
 await navigate('逻辑模型');await page.getByRole('button',{name:'新增逻辑模型',exact:true}).click();await page.getByLabel('逻辑模型 ID',{exact:true}).fill('vector');await page.getByRole('combobox',{name:'模型类型',exact:true}).selectOption('embedding');await page.getByLabel('Deployment ID 1',{exact:true}).fill('browser-embedding');await page.getByRole('combobox',{name:'Provider 连接 1',exact:true}).selectOption('mock-openai');await page.getByLabel('上游模型 1',{exact:true}).fill('mock-embedding');await page.getByLabel('SSE 1',{exact:true}).uncheck();await page.getByLabel('自定义向量维度 1',{exact:true}).check();await price(page,1);await page.getByRole('button',{name:'创建配置草稿',exact:true}).click();await expect(page.getByText(/草稿 #3 已创建/)).toBeVisible();await publish(3)
 response=await request.post('/v1/embeddings',{headers:{Authorization:`Bearer ${secret}`},data:{model:'vector',input:'hello',dimensions:3}});expect(response.status()).toBe(200);expect((await response.json()).data[0].embedding).toHaveLength(3)
 await navigate('网关概览');await page.getByLabel('项目 ID',{exact:true}).fill('browser-project');await page.getByRole('button',{name:'↻ 刷新数据'}).click();await expect(page.getByRole('cell',{name:'vector',exact:true})).toBeVisible();await expect(page.getByRole('cell',{name:'balanced',exact:true})).toBeVisible();await page.screenshot({path:testInfo.outputPath('overview-populated.png'),fullPage:true})
 await page.emulateMedia({colorScheme:'dark'})
 // Verify rendered contrast, not stylesheet source: dark tokens must reach
 // inherited text as well as panel backgrounds.
 await expect.poll(()=>page.locator('.stats strong').first().evaluate(element=>{
  const luminance=(color:string)=>{const channels=(color.match(/[\d.]+/g)??[]).slice(0,3).map(v=>Number(v)/255).map(v=>v<=0.04045?v/12.92:((v+0.055)/1.055)**2.4);return channels[0]*0.2126+channels[1]*0.7152+channels[2]*0.0722}
  const ink=luminance(getComputedStyle(element).color),surface=luminance(getComputedStyle(element.closest('.stats')!).backgroundColor)
  return (Math.max(ink,surface)+0.05)/(Math.min(ink,surface)+0.05)
 })).toBeGreaterThanOrEqual(4.5)
 await page.screenshot({path:testInfo.outputPath('overview-dark.png'),fullPage:true,animations:'disabled'});await page.emulateMedia({colorScheme:'light'})
 await navigate('请求账本');await page.getByLabel('项目 ID',{exact:true}).fill('browser-project');await expect(page.getByRole('button',{name:/查看请求/}).first()).toBeVisible();await page.screenshot({path:testInfo.outputPath('ledger.png'),fullPage:true});await page.getByRole('button',{name:/查看请求/}).first().click();await expect(page.getByRole('button',{name:/查看 attempt/}).first()).toBeVisible();await page.keyboard.press('Escape')

 await navigate('配额与预算');await page.getByLabel('资源 ID',{exact:true}).fill('browser-project');await page.getByRole('button',{name:'加载策略'}).click();await page.getByLabel('月度预算（USD micros）',{exact:true}).fill('1');await page.getByLabel('确认更新实时策略，保留既有消耗和预留').check();await page.getByRole('button',{name:'保存策略'}).click()
 await expect(page.getByText('实时策略 v2')).toBeVisible()
 const stats=async()=>(await (await request.get(process.env.RM_E2E_MOCK!+'/_stats')).json()).calls as number
 const before=await stats();response=await infer('balanced');expect(response.status()).toBe(429);expect(await stats()).toBe(before)
 // Revoke with UI confirmation; the other instance must observe it immediately.
 await navigate('API 密钥');const row=page.getByRole('row').filter({hasText:'浏览器验证 Key'});await row.getByRole('button',{name:'撤销',exact:true}).click();await page.getByRole('button',{name:'确认撤销',exact:true}).click();await expect(page.getByRole('dialog')).toHaveCount(0)
 response=await infer('balanced',false,process.env.RM_E2E_SECOND!);expect(response.status()).toBe(401);expect(await stats()).toBe(before)
 await navigate('配置发布');await page.getByRole('button',{name:'查看 #2',exact:true}).click();await page.getByRole('button',{name:'回滚到此版本',exact:true}).click();await page.getByRole('button',{name:'确认回滚到此版本',exact:true}).click();await page.getByRole('button',{name:'关闭',exact:true}).click();await expect(page.getByText('期望配置 #4',{exact:false})).toBeVisible()
 await expect.poll(async()=>page.getByText('版本一致',{exact:true}).count(),{timeout:15000}).toBe(2)
 await page.screenshot({path:testInfo.outputPath('revisions.png'),fullPage:true})
 await page.setViewportSize({width:390,height:844});await navigate('管理审计');await page.screenshot({path:testInfo.outputPath('mobile-audit.png'),fullPage:true})
 expect(await page.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth)).toBe(true)
 // Real browser session and independent inference credential boundaries.
 const forbidden=await page.request.post('/admin/api/v1/projects',{data:{name:'csrf-must-fail'}});expect(forbidden.status()).toBe(403)
 await page.getByRole('button',{name:'退出登录 ↗'}).click();await expect(page.getByLabel('管理员凭据')).toBeVisible()
 expect((await page.request.get('/admin/api/v1/state')).status()).toBe(401)
 expect(errors).toEqual([])
})
