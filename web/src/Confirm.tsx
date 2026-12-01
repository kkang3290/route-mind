import { useState } from 'react'
import { ErrorNotice, Modal } from './components'
import { useAction } from './hooks'
export function ConfirmButton({label,title,detail,onConfirm,danger=false}:{label:string;title:string;detail:string;onConfirm:()=>Promise<void>;danger?:boolean}){
 const [open,setOpen]=useState(false),action=useAction()
 async function confirm(){const done=await action.run(async()=>{await onConfirm();return true});if(done)setOpen(false)}
 return <><button className={danger?'danger':''} onClick={()=>{action.clear();setOpen(true)}}>{label}</button>{open&&<Modal title={title} onClose={()=>{if(!action.pending)setOpen(false)}}><p>{detail}</p><ErrorNotice error={action.error}/><div className="form-actions"><button disabled={action.pending} onClick={()=>setOpen(false)}>取消</button><button className={danger?'danger':'primary'} disabled={action.pending} onClick={()=>void confirm()}>{action.pending?'正在执行…':`确认${label}`}</button></div></Modal>}</>
}
