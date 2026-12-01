import { useState } from 'react'
import { keepPreviousData, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, type Page } from './api/client'
export function useResource<T>(path: string, refetchInterval?: number) {
 return useQuery({ queryKey: ['admin', path], queryFn: ({signal}) => api.data<T>(path, {signal}), refetchInterval })
}
export function useList<T>(path: string, filters = '') {
 const [page,setPage]=useState({path,filters,cursor:''})
 const cursor=page.path===path&&page.filters===filters?page.cursor:''
 const setCursor=(value:string)=>setPage({path,filters,cursor:value})
 const query=useQuery({queryKey:['admin',path,filters,cursor],queryFn:({signal})=>api.request<Page<T>>(`${path}?${filters}${filters?'&':''}limit=30${cursor?`&cursor=${encodeURIComponent(cursor)}`:''}`,{signal}),placeholderData:keepPreviousData})
 return { ...query, next:()=>setCursor(query.data?.next_cursor??''), first:()=>setCursor(''), cursor }
}
export function useAction() {
 const client=useQueryClient(),[pending,setPending]=useState(false),[error,setError]=useState<Error|null>(null)
 async function run<T>(action:()=>Promise<T>):Promise<T|undefined>{setPending(true);setError(null);try{const out=await action();await client.invalidateQueries({queryKey:['admin']});return out}catch(e){setError(e instanceof Error?e:new Error('操作失败'));return undefined}finally{setPending(false)}}
 return {run,pending,error,clear:()=>setError(null)}
}
