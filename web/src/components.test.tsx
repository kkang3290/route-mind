import { fireEvent, render, screen, within } from '@testing-library/react'
import { useState } from 'react'
import { expect, it } from 'vitest'
import { Modal } from './components'
it('keeps Escape in the top confirmation and restores focus without closing its parent',()=>{
 function Dialog(){const [open,setOpen]=useState(true),[child,setChild]=useState(false);return open?<Modal title="parent" onClose={()=>setOpen(false)}><button onClick={()=>setChild(true)}>open child</button>{child&&<Modal title="child" onClose={()=>setChild(false)}><button>confirm</button></Modal>}</Modal>:<span>closed</span>}
 render(<Dialog/>);const opener=screen.getByText('open child');fireEvent.click(opener)
 fireEvent.keyDown(within(screen.getByRole('dialog',{name:'child'})).getByText('confirm'),{key:'Escape'})
 expect(screen.queryByRole('dialog',{name:'child'})).not.toBeInTheDocument()
 expect(screen.getByRole('dialog',{name:'parent'})).toBeInTheDocument()
 expect(opener).toHaveFocus()
})
it('focuses the dialog while asynchronous detail content has no interactive controls',()=>{
 function Detail(){const [open,setOpen]=useState(true);return open?<Modal title="loading detail" onClose={()=>setOpen(false)}><p>loading</p></Modal>:<span>closed</span>}
 render(<Detail/>)
 const dialog=screen.getByRole('dialog',{name:'loading detail'})
 expect(dialog).toHaveFocus()
 fireEvent.keyDown(document.activeElement!,{key:'Escape'})
 expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
})
