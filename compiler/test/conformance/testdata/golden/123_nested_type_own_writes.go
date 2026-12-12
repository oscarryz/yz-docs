package main

import std "yz/runtime/rt"

type _fooBar struct {
	std.Cown
	_outer *Foo
	tag std.String
}

func New_fooBar(_outer *Foo, tag std.String) *_fooBar {
	return &_fooBar{
		_outer: _outer,
		tag: tag,
	}
}

func (self *_fooBar) String() string {
	return "_fooBar(_outer: " + std.StringifyRepr(self._outer) + ", tag: " + std.StringifyRepr(self.tag) + ")"
}

func (self *_fooBar) retag() std.Unit {
	self.tag = std.NewString("z")
	return std.TheUnit
}

func (self *_fooBar) Retag() std.Unit {
	return std.LazyUnit(std.Schedule(&self.Cown, func() std.Unit {
		return self.retag()
	}))
}

type Foo struct {
	std.Cown
	name std.String
}

func NewFoo(name std.String) *Foo {
	return &Foo{
		name: name,
	}
}

func (self *Foo) String() string {
	return "Foo(name: " + std.StringifyRepr(self.name) + ")"
}

func (self *Foo) rename() std.Unit {
	self.name = std.NewString("y")
	return std.TheUnit
}

func (self *Foo) Rename() std.Unit {
	return std.LazyUnit(std.Schedule(&self.Cown, func() std.Unit {
		return self.rename()
	}))
}

func (self *Foo) Name() std.String {
	return self.name
}

type _mainBoc struct {
	std.Cown
}

func (self *_mainBoc) String() string {
	return "{ " + "call: {}" + " }"
}

func (self *_mainBoc) Call() std.Unit {
	return std.LazyUnit(std.NewThunk(func() std.Unit {
		_bg0 := &std.BocGroup{}
		var f *Foo
		var b *_fooBar
		std.Schedule(&self.Cown, func() std.Unit {
			f = NewFoo(std.NewString("a"))
			b = New_fooBar(f, std.NewString("x"))
			_st0 := b.Retag()
			_bg0.Add(func() { _st0.Await() })
			_st1 := f.Rename()
			_bg0.Add(func() { _st1.Await() })
			return std.TheUnit
		}).Force()
		_bg0.Wait()
		std.Print(b.tag)
		std.Print(f.name)
		return std.TheUnit
	}))
}

var Main = &_mainBoc{}

func main() {
	Main.Call().Force()
}
